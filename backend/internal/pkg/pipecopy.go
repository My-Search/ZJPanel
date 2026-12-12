package pkg

import (
	"io"
	"os"
	"sync/atomic"
)

// DrainPipe 持续读取管道 pr，把数据转发到 w，直到写端全部关闭（读到 EOF 或错误）。
//
// 为什么需要它：os/exec 在 Stdout 是 io.Writer（非 *os.File）时会自建管道，而
// cmd.Wait 要等管道读到 EOF 才返回。命令里若有后台子进程（`sleep 100 &`、
// `nohup x &`、守护脚本），它们继承了写端且不退出 ⇒ 命令本体早已结束，Wait 却
// 一直阻塞到子进程退出，表现为 host_exec 卡住直到超时。改用自建管道 + 本函数
// 排空后，Wait 只等命令本体。
//
// 返回的 stopForward 用于「命令本体已退出、但后台子进程仍持有写端」的场景：
// 调用后不再把数据转发给 w（面板侧流已结束，继续编码+发帧纯属浪费），但读取
// 继续 —— 直接关掉读端会让后台子进程在下一次写时收到 SIGPIPE 被杀，那会把
// `python app.py &` 这类正常用法变成「命令一退出服务就死」；而完全不读会让
// 管道缓冲写满后子进程阻塞在 write 上。所以停止转发后改为丢弃。
//
// done 在读取循环结束时关闭，调用方可用它做有界等待（后台子进程一直写时
// done 不会关闭，这是预期行为）。
func DrainPipe(pr *os.File, w io.Writer) (stopForward func(), done <-chan struct{}) {
	var stopped atomic.Bool
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		defer pr.Close()
		buf := make([]byte, 32*1024)
		for {
			n, err := pr.Read(buf)
			if n > 0 {
				if stopped.Load() {
					continue // 丢弃：保持读取以免子进程阻塞，但不再转发
				}
				_, _ = w.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	return func() { stopped.Store(true) }, finished
}
