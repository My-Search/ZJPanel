//go:build darwin

package procstat

import "testing"

// nettop -P -x -l 1 -J bytes_in,bytes_out 的典型输出：进程名可能含空格，
// 数值可能是原始字节，也可能是「1.2 MiB」这种数值与单位分开的列。
func TestParseNettop(t *testing.T) {
	out := "time  bytes_in  bytes_out\n" +
		"Google Chrome H.1045  1234567  8912\n" +
		"nginx.2201  4.5 KiB  12 KiB\n" +
		"mDNSResponder.311  0  0\n" +
		"  \n"
	rows, ok := parseNettop(out)
	if !ok {
		t.Fatal("合法输出应判定为可用")
	}
	if c := rows[1045]; c.in != 1234567 || c.out != 8912 {
		t.Fatalf("原始字节解析错误: %+v", c)
	}
	if c := rows[2201]; c.in != 4608 || c.out != 12288 {
		t.Fatalf("带单位字节解析错误: %+v", c)
	}
	if _, exists := rows[311]; !exists {
		t.Fatal("零流量进程也应保留一行")
	}

	if _, ok := parseNettop("garbage output\n"); ok {
		t.Fatal("无法识别的输出不应标记为可用")
	}
}

func TestParseNettopBytes(t *testing.T) {
	cases := []struct {
		num, unit string
		want      uint64
		ok        bool
	}{
		{"12345", "", 12345, true},
		{"1.5K", "", 1536, true},
		{"2", "MiB", 2 << 20, true},
		{"1,234", "", 1234, true},
		{"10 KB/s", "", 10 << 10, true},
		{"abc", "", 0, false},
	}
	for _, c := range cases {
		got, ok := parseNettopBytes(c.num, c.unit)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("parseNettopBytes(%q,%q) = %d,%v; want %d,%v", c.num, c.unit, got, ok, c.want, c.ok)
		}
	}
}
