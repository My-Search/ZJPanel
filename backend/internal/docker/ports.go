package docker

import (
	"context"

	"github.com/docker/docker/api/types/container"
)

// PortBinding 运行中容器的一条发布端口（compose 项目归属 + 宿主/容器端口）。
// 只用于「关联已有网站」的疑似判定，不含容器 ID 等与 Docker 强绑定的信息。
type PortBinding struct {
	Project string // com.docker.compose.project 标签
	Dir     string // com.docker.compose.project.working_dir 标签
	Name    string // 容器名
	Public  int    // 宿主端口
	Private int    // 容器端口
}

// ComposePortBindings 列出运行中容器的发布端口（只读，用于把已有网站关联到 compose 应用）。
// Docker 不可用时返回错误，调用方按「无容器线索」降级处理。
func (s *Service) ComposePortBindings() ([]PortBinding, error) {
	cli, err := s.ready()
	if err != nil {
		return nil, err
	}
	list, err := cli.ContainerList(context.Background(), container.ListOptions{All: false})
	if err != nil {
		return nil, err
	}
	out := make([]PortBinding, 0, len(list))
	for _, c := range list {
		name := ""
		if len(c.Names) > 0 {
			name = c.Names[0]
		}
		for _, p := range c.Ports {
			if p.PublicPort == 0 {
				continue // 仅 EXPOSE 未发布：宿主机不可达，不能作为反代线索
			}
			out = append(out, PortBinding{
				Project: c.Labels["com.docker.compose.project"],
				Dir:     c.Labels["com.docker.compose.project.working_dir"],
				Name:    name,
				Public:  int(p.PublicPort),
				Private: int(p.PrivatePort),
			})
		}
	}
	return out, nil
}
