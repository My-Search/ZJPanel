package docker

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
)

// Workload 是面向运维验收的最小投影，不包含环境变量、完整标签、健康检查命令及日志。
type Workload struct {
	Name     string   `json:"name"`
	Service  string   `json:"service"`
	File     string   `json:"file"`
	State    string   `json:"state"`
	Health   string   `json:"health,omitempty"`
	Restarts int      `json:"restarts"`
	Ports    []string `json:"ports,omitempty"`
	Mounts   []string `json:"mounts,omitempty"`
}

// ComposeRuntime 只按准确工作目录关联；同名应用、临时 run 容器不能替代目标服务。
func (s *Service) ComposeRuntime(ctx context.Context, dir string) ([]Workload, error) {
	cli, err := s.ready()
	if err != nil {
		return nil, err
	}
	const prefix = "com.docker.compose."
	list, err := cli.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", prefix+"project.working_dir="+dir))})
	if err != nil {
		return nil, err
	}
	if len(list) > 64 {
		return nil, fmt.Errorf("compose workload limit exceeded")
	}
	out := make([]Workload, 0, len(list))
	for _, c := range list {
		labels := c.Labels
		if dir == "" || labels[prefix+"project.working_dir"] != dir || strings.EqualFold(labels[prefix+"oneoff"], "true") {
			continue
		}
		info, err := cli.ContainerInspect(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		if info.ContainerJSONBase == nil || info.State == nil {
			return nil, fmt.Errorf("container state unavailable")
		}
		w := Workload{Name: strings.TrimPrefix(info.Name, "/"), Service: labels[prefix+"service"], State: info.State.Status, Restarts: info.RestartCount}
		if file := labels[prefix+"project.config_files"]; file != "" && !strings.Contains(file, ",") && path.Dir(file) == path.Clean(dir) {
			w.File = path.Base(file)
		}
		if info.State.Health != nil {
			w.Health = info.State.Health.Status
		}
		for _, port := range c.Ports {
			if port.PublicPort != 0 && port.Type == "tcp" {
				w.Ports = append(w.Ports, fmt.Sprintf("%d:%d", port.PublicPort, port.PrivatePort))
			}
		}
		for _, mount := range info.Mounts {
			w.Mounts = append(w.Mounts, mount.Destination)
		}
		out = append(out, w)
	}
	return out, nil
}
