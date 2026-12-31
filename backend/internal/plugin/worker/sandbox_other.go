//go:build !linux || (!amd64 && !arm64)

package worker

// 其他平台仍执行导入白名单、进程分离和逐请求授权；Windows 另由父进程绑定 Job Object。
func confine() error { return nil }
