package procstat

import (
	"encoding/binary"
	"testing"
)

// 这些报文解析与平台无关（Linux 采样器与单测共用），因此在所有平台都跑。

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

// buildNLMsg 按内核 struct nlmsghdr 打包：长度 u32@0、类型 u16@4、flags u16@6。
func buildNLMsg(msgType uint16, payload []byte) []byte {
	msg := make([]byte, 16+len(payload))
	binary.LittleEndian.PutUint32(msg[0:], uint32(len(msg)))
	binary.LittleEndian.PutUint16(msg[4:], msgType)
	copy(msg[16:], payload)
	return msg
}

func TestBuildDiagRequest(t *testing.T) {
	// idiag_ext 必须是 INET_DIAG_INFO 对应的位（1<<1 = 2）；写成 1<<2 会变成 VEGASINFO，
	// 拿不到 tcp_info，所有进程网速恒为 0。
	if idiagExtInfo != 2 {
		t.Fatalf("idiagExtInfo = %d, want 2 (1 << (INET_DIAG_INFO-1))", idiagExtInfo)
	}
	req := buildDiagRequest(10, 6) // AF_INET6 + IPPROTO_TCP
	if got := binary.LittleEndian.Uint32(req[0:]); int(got) != len(req) {
		t.Fatalf("nlmsg_len = %d, want %d", got, len(req))
	}
	if got := binary.LittleEndian.Uint16(req[4:]); got != sockDiagByFamily {
		t.Fatalf("nlmsg_type = %d, want %d", got, sockDiagByFamily)
	}
	if got := binary.LittleEndian.Uint16(req[6:]); got != nlFlagRequest|nlFlagDump {
		t.Fatalf("nlmsg_flags = %#x, want %#x", got, nlFlagRequest|nlFlagDump)
	}
	if req[16] != 10 || req[17] != 6 || req[18] != 2 {
		t.Fatalf("inet_diag_req_v2 头字段错误: family=%d proto=%d ext=%d", req[16], req[17], req[18])
	}
	if got := binary.LittleEndian.Uint32(req[20:]); got != 0xFFFFFFFF {
		t.Fatalf("idiag_states = %#x, want 全状态", got)
	}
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
	msg := buildNLMsg(sockDiagByFamily, buildDiagMsg(9, 10, 20))
	var got []tcpSocket
	done, err := parseDiagDump(msg, &got)
	if err != nil || done {
		t.Fatalf("解析异常: done=%v err=%v", done, err)
	}
	if len(got) != 1 || got[0].inode != 9 {
		t.Fatalf("消息聚合错误: %+v", got)
	}

	// 多条消息连续到达：同一帧里两个套接字都要收下。
	two := append(append([]byte{}, msg...), buildNLMsg(sockDiagByFamily, buildDiagMsg(10, 30, 40))...)
	got = got[:0]
	if _, err := parseDiagDump(two, &got); err != nil || len(got) != 2 {
		t.Fatalf("同帧多消息解析失败: len=%d err=%v", len(got), err)
	}

	// NLMSG_DONE 结束本轮 dump
	if done, err := parseDiagDump(buildNLMsg(nlmsgDone, nil), &got); !done || err != nil {
		t.Fatalf("NLMSG_DONE 应结束本轮: done=%v err=%v", done, err)
	}
}
