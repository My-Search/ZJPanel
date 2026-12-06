package compose

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// 目录内 compose 文件的「一级 / 二级」模型。
//
// 一个目录 = 一个应用（ComposeProject.Dir 唯一索引），目录里的多份 compose 文件是该应用的
// 文件维度：一级是主文件（docker-compose.yml 等固定名），其余同目录的 docker-compose.<name>.yml
// 视为二级变体（asr / tts / site.ghcr 这类按用途拆分的文件）。
//   - 一级优先取固定名；目录里只有变体时，按文件名排序的第一个提升为一级（不出现「空一级」）；
//   - 二级与一级共用目录下同一份 zjpanel.json，站点靠 sites[].file 归属；
//   - 执行 up/down/restart 时只 -f 目标文件，不与一级叠加（变体是自包含的完整栈）。

// composeNames 一级 compose 文件名，按优先级取第一个存在的。
var composeNames = []string{"docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml"}

// variantRe 二级变体：docker-compose.<name>.yml / compose.<name>.yml。
// 捕获段允许点分（site.ghcr），但必须至少有一个点才构成变体，
// 否则 docker-compose.yaml 自己也会被当成变体。
var variantRe = regexp.MustCompile(`^(?:docker-compose|compose)\.([A-Za-z0-9._-]+)\.ya?ml$`)

// variantExclude 变体名最后一段命中这些词时不参与执行：
// override 是 compose 自动叠加约定（单独 -f 跑不完整），其余是示例/模板/备份文件。
var variantExclude = map[string]bool{
	"override": true, "example": true, "sample": true,
	"bak": true, "dist": true, "template": true, "tmpl": true,
}

// ComposeFileInfo 目录内单个 compose 文件的解析结果。
type ComposeFileInfo struct {
	File     string        `json:"file"`    // 文件名，不含目录
	Primary  bool          `json:"primary"` // 一级（主文件）
	Services []ServiceInfo `json:"services"`
}

// composeFileNames 返回目录内的 compose 文件：一级名 + 排序后的二级变体名。
// 一级不存在而变体存在时，第一个变体提升为一级。
func composeFileNames(dir string) (string, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", nil, fmt.Errorf("无法读取目录 %s: %w", dir, err)
	}
	present := make(map[string]bool, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			present[e.Name()] = true
		}
	}
	primary := ""
	for _, n := range composeNames {
		if present[n] {
			primary = n
			break
		}
	}
	var variants []string
	for name := range present {
		if name == primary || !isComposeVariant(name) {
			continue
		}
		variants = append(variants, name)
	}
	sort.Strings(variants)
	if primary == "" {
		if len(variants) == 0 {
			return "", nil, fmt.Errorf("目录中未找到 compose 文件")
		}
		primary, variants = variants[0], variants[1:]
	}
	return primary, variants, nil
}

// IsComposeFile 判断文件名是否属于面板可识别的一级名或可执行变体（备份扫描目录用）。
func IsComposeFile(name string) bool {
	for _, n := range composeNames {
		if name == n {
			return true
		}
	}
	return isComposeVariant(name)
}

// isComposeVariant 判断文件名是否是可单独执行的二级变体。
func isComposeVariant(name string) bool {
	m := variantRe.FindStringSubmatch(name)
	if m == nil {
		return false
	}
	segs := strings.Split(m[1], ".")
	return !variantExclude[strings.ToLower(segs[len(segs)-1])]
}

// discoverComposeFiles 解析目录内全部 compose 文件（一级在前，二级按文件名排序）。
func discoverComposeFiles(dir string) ([]ComposeFileInfo, error) {
	primary, variants, err := composeFileNames(dir)
	if err != nil {
		return nil, err
	}
	out := make([]ComposeFileInfo, 0, len(variants)+1)
	for i, name := range append([]string{primary}, variants...) {
		f, err := parseComposeFile(dir, name)
		if err != nil {
			// 一级解析失败是整个应用不可用，直接报错；二级损坏只跳过，不影响一级与其它变体。
			if i == 0 {
				return nil, err
			}
			continue
		}
		out = append(out, ComposeFileInfo{File: name, Primary: i == 0, Services: servicesOf(f)})
	}
	return out, nil
}

// primaryComposeFile 目录内一级文件名（无则报错）。
func primaryComposeFile(dir string) (string, error) {
	primary, _, err := composeFileNames(dir)
	return primary, err
}

// resolveComposeFile 把调用方传入的文件名规整为目录内实际存在的一级/二级文件。
// 空串 = 一级；传入不在目录里的名字直接报错，避免拼出可执行任意路径的 -f 参数。
func resolveComposeFile(dir, file string) (string, error) {
	primary, variants, err := composeFileNames(dir)
	if err != nil {
		return "", err
	}
	if file == "" || file == primary {
		return primary, nil
	}
	if filepath.Base(file) != file || strings.ContainsAny(file, `/\`) {
		return "", fmt.Errorf("非法的 compose 文件名: %s", file)
	}
	for _, v := range variants {
		if v == file {
			return file, nil
		}
	}
	return "", fmt.Errorf("目录 %s 下没有 compose 文件 %s", dir, file)
}

// parseComposeFile 解析指定 compose 文件（项目名/服务/发布端口），不依赖完整 compose-go。
func parseComposeFile(dir, name string) (*composeFile, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败: %w", name, err)
	}
	var f composeFile
	if err := yaml.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s 解析失败: %w", name, err)
	}
	return &f, nil
}

// parseCompose 解析目录一级 compose 文件。
func parseCompose(dir string) (*composeFile, error) {
	name, err := primaryComposeFile(dir)
	if err != nil {
		return nil, err
	}
	return parseComposeFile(dir, name)
}
