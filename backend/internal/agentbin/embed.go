package agentbin

import "embed"

// 面板专用的全平台 Agent 嵌入目录。构建前由 scripts/build-agents.sh 生成
// zjagent-<goos>-<arch>[.exe].gz；bin/.gitkeep 保证空目录也能编译。
//
//go:embed all:bin
var distFS embed.FS
