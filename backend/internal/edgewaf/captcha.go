package edgewaf

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

// 交互点击的证明不能代替验证码。验证码只允许一次提交，失败也立即作废。
type captchaStore struct {
	mu       sync.Mutex
	pending  map[string]puzzle
	failures map[string]failureSample
	sweep    time.Time
}
type puzzle struct {
	expires time.Time
	answer  string
	binding string
}
type failureSample struct {
	count   int
	expires time.Time
}

const (
	captchaMaxFailures = 5
	captchaFailWindow  = time.Minute
)

func (s *captchaStore) blocked(binding string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.failures[binding]
	return ok && v.expires.After(now) && v.count >= captchaMaxFailures
}
func (s *captchaStore) failed(binding string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failures == nil {
		s.failures = map[string]failureSample{}
	}
	v, ok := s.failures[binding]
	if !ok {
		if len(s.failures) >= 4096 {
			return
		}
		s.failures[binding] = failureSample{1, now.Add(captchaFailWindow)}
		return
	}
	if !v.expires.After(now) {
		v.count = 0
	}
	v.count++
	v.expires = now.Add(captchaFailWindow)
	s.failures[binding] = v
}
func (s *captchaStore) cleared(binding string) {
	s.mu.Lock()
	delete(s.failures, binding)
	s.mu.Unlock()
}

func (e *Engine) captchaBinding(q Request) string {
	return e.opaque("captcha", q.Site+"\x00"+q.IP+"\x00"+q.Headers.Get("User-Agent"))
}
func (e *Engine) captchaCookie(q Request, period int64) string {
	return e.opaque("solved", e.proof(q, period))
}
func (e *Engine) captchaVerified(q Request, now time.Time) bool {
	c, err := (&http.Request{Header: q.Headers}).Cookie("zjp_captcha")
	if err != nil {
		return false
	}
	for _, period := range []int64{now.Unix() / 300, now.Unix()/300 - 1} {
		if hmac.Equal([]byte(c.Value), []byte(e.captchaCookie(q, period))) {
			return true
		}
	}
	return false
}
func (e *Engine) newCaptcha(q Request, now time.Time) string {
	binding := e.captchaBinding(q)
	if (&e.captchas).blocked(binding, now) {
		return ""
	}
	id := rand.Text()
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return ""
	}
	p := puzzle{now.Add(2 * time.Minute), fmt.Sprintf("%06d", n.Int64()), binding}
	s := &e.captchas
	s.mu.Lock()
	if s.pending == nil {
		s.pending = map[string]puzzle{}
	}
	if !now.Before(s.sweep) {
		for k, old := range s.pending {
			if !old.expires.After(now) {
				delete(s.pending, k)
			}
		}
		for k, old := range s.failures {
			if !old.expires.After(now) {
				delete(s.failures, k)
			}
		}
		s.sweep = now.Add(time.Second * 5)
	}
	if len(s.pending) >= 4096 {
		s.mu.Unlock()
		return ""
	}
	s.pending[id] = p
	s.mu.Unlock()
	return id + ":" + digitImage(p.answer)
}
func (e *Engine) solve(q Request, now time.Time) string {
	values := q.Headers.Values("X-Zjp-Captcha")
	if q.Method != "GET" || len(values) != 1 || len(values[0]) > 64 {
		return ""
	}
	binding := e.captchaBinding(q)
	if (&e.captchas).blocked(binding, now) {
		return ""
	}
	id, answer, ok := strings.Cut(values[0], ":")
	if !ok {
		e.captchas.failed(binding, now)
		return ""
	}
	s := &e.captchas
	s.mu.Lock()
	p, found := s.pending[id]
	delete(s.pending, id)
	s.mu.Unlock()
	if !found || !p.expires.After(now) || p.binding != binding || !hmac.Equal([]byte(p.answer), []byte(answer)) {
		if found && p.binding == binding {
			e.captchas.failed(binding, now)
		}
		return ""
	}
	e.captchas.cleared(binding)
	e.clearVerification(q)
	return e.captchaCookie(q, now.Unix()/300)
}

const challengeBits = 16

func fnv1a32(s string) uint32 {
	x := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		x ^= uint32(s[i])
		x *= 16777619
	}
	return x
}

// 交互验证要求浏览器在绑定当前客户端的随机证明上完成 16 位工作量证明，
// 页面没有脚本时无法设置证明 Cookie。
func (e *Engine) solveChallenge(q Request, now time.Time, value string) string {
	if q.Method != "GET" {
		return ""
	}
	token, nonce, ok := strings.Cut(value, ":")
	if !ok || len(nonce) == 0 || len(nonce) > 10 {
		return ""
	}
	var n uint64
	for i := 0; i < len(nonce); i++ {
		if nonce[i] < '0' || nonce[i] > '9' {
			return ""
		}
		n = n*10 + uint64(nonce[i]-'0')
		if n > 1<<32 {
			return ""
		}
	}
	t := now.Unix() / 300
	valid := hmac.Equal([]byte(token), []byte(e.proof(q, t))) || hmac.Equal([]byte(token), []byte(e.proof(q, t-1)))
	if !valid || fnv1a32(token+":"+nonce)&(1<<challengeBits-1) != 0 {
		return ""
	}
	e.clearVerification(q)
	return token
}

// 使用本地位图，页面中只有随机索引和 PNG，不包含答案或第三方追踪脚本。
func digitImage(answer string) string {
	glyphs := [10][7]byte{
		{14, 17, 17, 17, 17, 17, 14}, {4, 12, 4, 4, 4, 4, 14}, {14, 17, 1, 2, 4, 8, 31}, {30, 1, 1, 14, 1, 1, 30}, {2, 6, 10, 18, 31, 2, 2},
		{31, 16, 16, 30, 1, 1, 30}, {14, 16, 16, 30, 17, 17, 14}, {31, 1, 2, 4, 8, 8, 8}, {14, 17, 17, 14, 17, 17, 14}, {14, 17, 17, 15, 1, 1, 14},
	}
	img := image.NewGray(image.Rect(0, 0, 186, 48))
	var noise [600]byte
	rand.Read(noise[:])
	for i := range img.Pix {
		img.Pix[i] = 245
	}
	for i := 20; i < len(noise); i += 2 {
		img.SetGray(int(noise[i])%186, int(noise[i+1])%48, color.Gray{144})
	}
	for i, d := range answer {
		left, top := 6+30*i+int(noise[2*i]%5), 4+int(noise[2*i+1]%12)
		for y := 0; y < 28; y++ {
			for x := 0; x < 20; x++ {
				if glyphs[d-'0'][y/4]&(16>>(x/4)) != 0 {
					img.SetGray(left+x+(y-14)*(int(noise[12+i]%5)-2)/10, top+y+int(noise[20+i]%3)-1, color.Gray{29})
				}
			}
		}
	}
	// 三条随机干扰线覆盖字符，保持人眼可读但提高简单模板匹配的成本。
	for i := 0; i < 3; i++ {
		x0, y0 := int(noise[30+3*i])%60, int(noise[31+3*i])%48
		dx, dy := 120+int(noise[32+3*i])%60, int(noise[33+3*i])%40-20
		for x := 0; x < dx; x++ {
			if px := x0 + x; px < 186 {
				if py := y0 + dy*x/dx; py >= 0 && py < 48 {
					img.SetGray(px, py, color.Gray{110})
				}
			}
		}
	}
	var b bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if enc.Encode(&b, img) != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(b.Bytes())
}
