//go:build windows && !amd64 && !arm64

package procstat

// 32 位 Windows：EVENT_TRACE_* 结构按 4/8 混合对齐，Go 的 386 布局与 MSVC 不一致，
// 不实现 ETW 采样，直接按「不支持」处理（前端隐藏网速列）。

type unsupportedNetSampler struct{}

func newNetSampler() netSampler { return unsupportedNetSampler{} }

func (unsupportedNetSampler) Sample([]int32) (map[int32]netCounter, bool) { return nil, false }

func (unsupportedNetSampler) Close() {}
