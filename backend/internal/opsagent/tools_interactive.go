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
		Desc: "启动一个只读子代理执行独立的调查/分析任务（有自己的上下文与完整工具轨迹），完成后返回最终报告。" +
			"适合可拆分的长链路排查、批量只读核对、独立取证；简单查询自己直接做，不要滥用。" +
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
			},
			"required": []string{"description", "prompt"},
		},
		Builtin: true,
	}
}
