//go:build linux

package procstat

import (
	"encoding/binary"
	"testing"
)

func TestParseSocketLink(t *testing.T) {
	if ino, ok := parseSocketLink("socket:[123456]"); !ok || ino != 123456 {
		t.Fatalf("socket 链接解析失败: ino=%d ok=%v", ino, ok)
	}
	for _, bad := range []string{"/tmp/file", "socket:[abc]", "socket:", "pipe:[1234]"} {
		if _, ok := parseSocketLink(bad); ok {
			t.Fatalf("%q 不应被识别为 socket inode", bad)
		}
	}
}

// buildDiagMsg 构造一条 inet_diag_msg + INET_DIAG_INFO 属性，用于验证解析偏移。
func buildDiagMsg(inode uint32, sent, recv uint64) []byte {
	msg := make([]byte, diagMsgLen+4+tcpInfoMinLen)
	binary.LittleEndian.PutUint32(msg[68:], inode)
	attr := msg[diagMsgLen:]
	binary.LittleEndian.PutUint16(attr[0:], uint16(4+tcpInfoMinLen))
	binary.LittleEndian.PutUint16(attr[2:], inetDiagInfo)
	info := attr[4:]
	binary.LittleEndian.PutUint64(info[tcpInfoAckedOff:], sent)
	binary.LittleEndian.PutUint64(info[tcpInfoRecvOff:], recv)
	return msg
}

func TestParseDiagMsg(t *testing.T) {
	sk, ok := parseDiagMsg(buildDiagMsg(5566, 1234, 98765))
	if !ok {
		t.Fatal("带 INET_DIAG_INFO 的消息应解析成功")
	}
	if sk.inode != 5566 || sk.sent != 1234 || sk.recv != 98765 {
		t.Fatalf("字段偏移错误: %+v", sk)
	}

	// 没有 INFO 属性（短 tcp_info）时跳过，避免读到不存在的累计字节。
	bare := make([]byte, diagMsgLen)
	binary.LittleEndian.PutUint32(bare[68:], 42)
	attr := make([]byte, 4+100)
	binary.LittleEndian.PutUint16(attr[0:], uint16(len(attr)))
	binary.LittleEndian.PutUint16(attr[2:], inetDiagInfo)
	if _, ok := parseDiagMsg(append(bare, attr...)); ok {
		t.Fatal("tcp_info 过短时不应解析成功")
	}
	if _, ok := parseDiagMsg([]byte{1, 2, 3}); ok {
		t.Fatal("过短消息不应解析成功")
	}
}

func TestParseDiagDump(t *testing.T) {
	inner := buildDiagMsg(9, 10, 20)
	nlmsg := make([]byte, 16+len(inner))
	binary.LittleEndian.PutUint32(nlmsg[0:], uint32(len(nlmsg)))
	binary.LittleEndian.PutUint16(nlmsg[4:], sockDiagByFamily)
	copy(nlmsg[16:], inner)

	var got []tcpSocket
	done, err := parseDiagDump(nlmsg, &got)
	if err != nil || done {
		t.Fatalf("解析异常: done=%v err=%v", done, err)
	}
	if len(got) != 1 || got[0].inode != 9 {
		t.Fatalf("消息聚合错误: %+v", got)
	}

	// NLMSG_DONE 后结束
	doneMsg := make([]byte, 16)
	binary.LittleEndian.PutUint32(doneMsg[0:], 16)
	binary.LittleEndian.PutUint16(doneMsg[4:], nlmsgDone)
	if done, _ := parseDiagDump(doneMsg, &got); !done {
		t.Fatal("NLMSG_DONE 应结束本轮 dump")
	}
}
