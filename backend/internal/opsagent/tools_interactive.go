package opsagent

// ask_user / subagent 的模型可见定义。实现分别在 ask.go / subagent.go：
// 这两个工具需要会话级等待/子运行循环，不能走无状态的 dispatchRich。

func askTool() agentTool {
	return agentTool{
		Name: "ask_user",
		Desc: "向用户发起结构化提问并等待回答（1-4 个问题，每题 2-4 个选项，可多选）。" +
			"仅在关键决策确实需要用户拍板、且无法从上下文/默认值推断时使用；能从现状推断的选择自己决定并在回答中说明。" +
			"界面会自动提供「其他」自定义输入；推荐选项放第一个并在 label 末尾加「（推荐）」。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"questions": map[string]any{
					"type": "array", "minItems": 1, "maxItems": askMaxQuestions,
					"description": "要问用户的问题列表",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"question": map[string]any{"type": "string", "description": "完整问题文本，具体、无歧义"},
							"header":   map[string]any{"type": "string", "description": "3-12 字短标题，用于卡片标签"},
							"multiSelect": map[string]any{
								"type": "boolean", "description": "是否允许多选，默认 false",
							},
							"options": map[string]any{
								"type": "array", "minItems": askMinOptions, "maxItems": askMaxOptions,
								"items": map[string]any{
									"type": "object",
									"properties": map[string]any{
										"label":       map[string]any{"type": "string", "description": "选项短标签（回答值）"},
										"description": map[string]any{"type": "string", "description": "一句话说明影响/区别"},
									},
									"required": []string{"label", "description"},
								},
							},
						},
						"required": []string{"question", "header", "options"},
					},
				},
			},
			"required": []string{"questions"},
		},
		Builtin: true,
	}
}

func subagentTool() agentTool {
	return agentTool{
		Name: "subagent",
		Desc: "启动一个只读子代理执行独立的调查/分析任务（有自己的上下文与完整工具轨迹）。" +
			"默认后台运行：立即返回子会话 id，你可以连续派发多个（批量/并行）；完成后会自动通知并附报告，主动 await 则直接返回结果。" +
			"适合可拆分的长链路排查、批量只读核对、独立取证；简单查询自己直接做，不要滥用。" +
			"需要立刻拿结果时传 run_in_background=false（阻塞等待），或稍后用 await 指定 targets=[\"sub:<id>\"] 等待（也可与后台命令混合等待）。" +
			"本轮结束时若子代理仍在运行，系统会提醒你 await 或 cancel，不能直接收尾。" +
			"子代理不能修改配置/文件、不能发通知、不能向用户提问、不能再派生子代理；" +
			"它的报告不会自动展示给用户，你必须在最终回答中核对并转述关键结论。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"description": map[string]any{"type": "string", "description": "3-8 字任务短名（显示在进度卡上）"},
				"prompt": map[string]any{"type": "string",
					"description": "交给子代理的完整任务说明：目标、范围、已知线索、期望输出；子代理看不到父会话历史，必须写清楚"},
				"subagent_type": map[string]any{
					"type": "string", "enum": []string{SubAgentGeneral, SubAgentExplore},
					"description": "子代理类型：general-purpose 全量只读工具；Explore 收窄到检索/读取类工具。默认 general-purpose",
				},
				"run_in_background": map[string]any{
					"type":        "boolean",
					"description": "默认 true：后台运行并立即返回，完成后自动通知；false=阻塞等待本次子代理完成并直接返回报告（短任务用）",
				},
			},
			"required": []string{"description", "prompt"},
		},
		Builtin: true,
	}
}

func subagentWaitTool() agentTool {
	return agentTool{
		Name: "subagent_wait",
		Desc: "等待一个或多个子代理完成并返回状态与最终报告；不传 sessionIds 时等待当前全部运行中的子代理。" +
			"批量派发后需要汇总结果时使用；timeoutSec 默认 120，最大 600。等待过的子代理不会再重复发送完成通知。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"sessionIds": map[string]any{
					"type": "array", "items": map[string]any{"type": "integer"},
					"description": "要等待的子代理会话 id（来自 subagent 返回或 subagent_list）；省略/空=全部运行中",
				},
				"timeoutSec": map[string]any{
					"type": "integer", "minimum": 1, "maximum": subAgentWaitMaxSec,
					"description": "超时秒数，默认 120",
				},
			},
		},
		Builtin: true,
	}
}

func awaitTool() agentTool {
	return agentTool{
		Name: "await",
		Desc: "等待一个或多个后台任务完成，返回状态与结果；可混合等待后台命令与子代理。" +
			"targets 用 cmd:<id>（host_exec 超时转后台返回的 ID）和 sub:<id>（子代理会话 ID）；" +
			"省略/空 = 等待本会话全部运行中的后台命令与子代理。timeoutSec 默认 180、最大 600；" +
			"等待过的任务不会再重复发送完成通知。本轮结束时若仍有后台任务，系统会提醒你必须 await 或 cancel。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"targets": map[string]any{
					"type": "array", "items": map[string]any{"type": "string"},
					"description": "目标列表，格式 cmd:<命令任务ID> 或 sub:<子代理会话ID>；省略/空=全部运行中的后台任务",
				},
				"timeoutSec": map[string]any{
					"type": "integer", "minimum": 1, "maximum": awaitMaxSec,
					"description": "超时秒数，默认 180",
				},
			},
		},
		Builtin: true,
	}
}

func cancelTool() agentTool {
	return agentTool{
		Name: "cancel",
		Desc: "终止本会话的后台命令或子代理。targets 格式同 await（cmd:<id> / sub:<id>）；" +
			"省略/空 = 终止全部运行中的后台任务。不需要后台结果时必须用它明确终止，不能让任务悬空。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"targets": map[string]any{
					"type": "array", "items": map[string]any{"type": "string"},
					"description": "要终止的后台任务，格式 cmd:<命令任务ID> 或 sub:<子代理会话ID>；省略/空=全部运行中",
				},
			},
		},
		Builtin: true,
	}
}

func subagentListTool() agentTool {
	return agentTool{
		Name:    "subagent_list",
		Desc:    "列出本会话派生的全部子代理（id、状态、类型、tokens、工具数、耗时、结果摘要），只读。用于查看批量派发后哪些已完成/仍在运行。",
		Schema:  map[string]any{"type": "object", "properties": map[string]any{}},
		Builtin: true,
	}
}
