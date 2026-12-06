package workload

func ConsumerScopes() []string {
	return []string{"inference", "models_read", "guardrails", "tools", "agents", "traces_write", "delegate"}
}
