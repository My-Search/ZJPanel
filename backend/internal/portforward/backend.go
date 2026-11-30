package portforward

import "context"

// LocalBackend 面板本机模式：直接调用进程内 Manager，不经过 Agent RPC。
// 面板容器使用 host 网络且具备 NET_ADMIN，监听与 nft 操作都在宿主内核生效。
type LocalBackend struct {
	Manager *Manager
}

func (b *LocalBackend) Apply(ctx context.Context, revision int64, specs []Spec, force bool) (Status, error) {
	return b.Manager.Apply(ctx, revision, specs, force)
}

func (b *LocalBackend) Status(ctx context.Context) (Status, error) {
	return b.Manager.Status(ctx)
}
