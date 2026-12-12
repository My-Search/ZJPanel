package panelself

import (
	"os"
	"path/filepath"
	"testing"
)

// 真实 mountinfo 片段（取自官方部署的容器）：/data 与 /opt 都是 bind 挂载。
const sampleMountInfo = `1436 1427 253:2 /opt /opt rw,relatime - ext4 /dev/vda2 rw
1437 1427 253:2 /opt/zjpanel/data /data rw,relatime - ext4 /dev/vda2 rw
1438 1427 253:2 /opt/zjpanel/nginx/conf /etc/nginx rw,relatime - ext4 /dev/vda2 rw
1439 1427 0:52 / / rw,relatime - overlay overlay rw,lowerdir=/var/lib/docker/overlay2/l/ABC
1440 1427 0:60 / /proc rw,nosuid - proc proc rw
1441 1427 0:61 / /sys rw,nosuid - sysfs sysfs rw
1442 1427 253:2 /opt/zjpanel/data/plugins-data/browser /data/plugins-data/browser rw,relatime - ext4 /dev/vda2 rw
`

// withMountInfo 用临时文件替换挂载表，返回还原函数。
func withMountInfo(t *testing.T, content string) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "mountinfo")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("写入挂载表失败: %v", err)
	}
	old := mountInfoPath
	mountInfoPath = p
	t.Cleanup(func() { mountInfoPath = old })
}

func TestHostPathTranslatesDataDir(t *testing.T) {
	Set(testScope())
	withMountInfo(t, sampleMountInfo)

	// 这正是 browser 插件截图返回的路径形态。
	got := HostPath("/data/plugins-data/browser/shots/tab-1.jpg")
	want := "/opt/zjpanel/data/plugins-data/browser/shots/tab-1.jpg"
	if got != want {
		t.Fatalf("换算结果不符: got %q want %q", got, want)
	}
}

// 最长挂载点优先：/data/plugins-data/browser 比 /data 更具体，必须命中前者。
func TestHostPathPrefersLongestMountPoint(t *testing.T) {
	Set(testScope())
	withMountInfo(t, sampleMountInfo)

	got := HostPath("/data/plugins-data/browser/shots/a.jpg")
	want := "/opt/zjpanel/data/plugins-data/browser/shots/a.jpg"
	if got != want {
		t.Fatalf("应命中更长的挂载点: got %q want %q", got, want)
	}
}

// /opt 自身也是挂载点，换算后应保持不变（源与挂载点相同）。
func TestHostPathIdentityMount(t *testing.T) {
	Set(testScope())
	withMountInfo(t, sampleMountInfo)

	if got := HostPath("/opt/landlord/data"); got != "/opt/landlord/data" {
		t.Fatalf("/opt 是恒等挂载，应原样返回，得到 %q", got)
	}
}

// 挂载点必须按路径段匹配：/database 不能被 /data 命中。
func TestHostPathDoesNotMatchSiblingPrefix(t *testing.T) {
	Set(testScope())
	withMountInfo(t, sampleMountInfo)

	if got := HostPath("/database/x.jpg"); got != "/database/x.jpg" {
		t.Fatalf("同前缀的兄弟目录不应被换算，得到 %q", got)
	}
}

// 非容器部署（二进制直跑）不做换算。
func TestHostPathSkipsWhenNotContainerized(t *testing.T) {
	Set(&Scope{Containerized: false, LoopbackIsHost: true, Detection: "binary"})
	withMountInfo(t, sampleMountInfo)

	if got := HostPath("/data/x.jpg"); got != "/data/x.jpg" {
		t.Fatalf("非容器部署应原样返回，得到 %q", got)
	}
}

// 挂载表读不到时原样返回，不能编造路径。
func TestHostPathFallsBackWhenMountTableMissing(t *testing.T) {
	Set(testScope())
	old := mountInfoPath
	mountInfoPath = filepath.Join(t.TempDir(), "not-exist")
	t.Cleanup(func() { mountInfoPath = old })

	if got := HostPath("/data/x.jpg"); got != "/data/x.jpg" {
		t.Fatalf("挂载表缺失时应原样返回，得到 %q", got)
	}
}

// 空路径与根路径不应 panic 或产出怪值。
func TestHostPathEdgeCases(t *testing.T) {
	Set(testScope())
	withMountInfo(t, sampleMountInfo)

	if got := HostPath(""); got != "" {
		t.Fatalf("空路径应原样返回，得到 %q", got)
	}
	if got := HostPath("/"); got != "/" {
		t.Fatalf("根路径不应被换算，得到 %q", got)
	}
}

// 八进制转义必须还原：宿主机目录名里带空格时 mountinfo 写成 \040。
func TestParseMountInfoUnescapesOctal(t *testing.T) {
	entries := parseMountInfo(`100 1 253:2 /srv/my\040apps /data rw - ext4 /dev/vda2 rw`)
	if len(entries) != 1 {
		t.Fatalf("应解析出 1 条挂载，得到 %d", len(entries))
	}
	if entries[0].Root != "/srv/my apps" {
		t.Fatalf("八进制转义未还原: %q", entries[0].Root)
	}
}

// 伪文件系统（overlay/proc/sysfs）不参与换算：它们的 root 字段与宿主机路径无关。
func TestParseMountInfoSkipsPseudoFilesystems(t *testing.T) {
	entries := parseMountInfo(sampleMountInfo)
	for _, e := range entries {
		if e.Point == "/" || e.Point == "/proc" || e.Point == "/sys" {
			t.Fatalf("伪文件系统不应进入换算表: %+v", e)
		}
	}
	if len(entries) != 4 {
		t.Fatalf("应保留 4 条块设备挂载，得到 %d: %+v", len(entries), entries)
	}
}
