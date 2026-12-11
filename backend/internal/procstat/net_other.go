//go:build !linux && !darwin && !windows

package procstat

// 其它平台（FreeBSD 等）没有现成的按进程网络字节来源：按「不支持」处理。

type unsupportedNetSampler struct{}

func newNetSampler() netSampler { return unsupportedNetSampler{} }

func (unsupportedNetSampler) Sample([]int32) (map[int32]netCounter, bool) { return nil, false }

func (unsupportedNetSampler) Close() {}
