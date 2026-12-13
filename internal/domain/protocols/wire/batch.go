package wire

type BatchStage uint8

const (
	BatchUnknown BatchStage = iota
	BatchValidating
	BatchInProgress
	BatchFinalizing
	BatchCancelling
	BatchTerminal
)

func BatchStageOf(status string) BatchStage {
	switch status {
	case "validating":
		return BatchValidating
	case "in_progress":
		return BatchInProgress
	case "finalizing":
		return BatchFinalizing
	case "cancelling":
		return BatchCancelling
	case "completed", "failed", "expired", "cancelled":
		return BatchTerminal
	default:
		return BatchUnknown
	}
}

// BatchEndpoint selects the result dialect without changing the
// endpoint spelling sent to providers such as legacy Azure deployments.
func BatchEndpoint(endpoint string) string {
	switch endpoint {
	case "/chat/completions", "/responses", "/completions", "/embeddings", "/moderations":
		return "/v1" + endpoint
	default:
		return endpoint
	}
}

type LineOperation string

const (
	LineGeneration LineOperation = "generation"
	LineEmbeddings LineOperation = "embeddings"
	LineModeration LineOperation = "moderation"
)

func BatchLineOperation(endpoint string) (LineOperation, bool) {
	switch BatchEndpoint(endpoint) {
	case "/v1/embeddings":
		return LineEmbeddings, true
	case "/v1/moderations":
		return LineModeration, true
	case "/v1/chat/completions", "/v1/responses", "/v1/completions":
		return LineGeneration, true
	default:
		return "", false
	}
}
