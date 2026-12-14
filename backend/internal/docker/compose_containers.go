package docker

import (
	"context"

	"github.com/docker/docker/api/types/container"
)

// ComposeContainer compose 项目下的一只容器（含已停止），用于判定应用是否整体停运。
// 只带项目归属与状态，不暴露容器 ID 等与 Docker 强绑定的信息。
type ComposeContainer struct {
	Project string // com.docker.compose.project 标签
	Dir     string // com.docker.compose.project.working_dir 标签
	Name    string // 容器名
	State   string // running / paused / restarting / exited / created / dead ...
}

// ComposeContainers 列出全部带 compose 归属的容器（All=true，含已停止）。
// Docker 不可用时返回错误，调用方据此提示而不要把所有应用误判为停用。
func (s *Service) ComposeContainers() ([]ComposeContainer, error) {
	cli, err := s.ready()
	if err != nil {
		return nil, err
	}
	list, err := cli.ContainerList(context.Background(), container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	out := make([]ComposeContainer, 0, len(list))
	for _, c := range list {
		project := c.Labels["com.docker.compose.project"]
		dir := c.Labels["com.docker.compose.project.working_dir"]
		if project == "" && dir == "" {
			continue // 非 compose 创建的容器与应用的停用判定无关
		}
		name := ""
		if len(c.Names) > 0 {
			name = c.Names[0]
		}
		out = append(out, ComposeContainer{Project: project, Dir: dir, Name: name, State: c.State})
	}
	return out, nil
}
