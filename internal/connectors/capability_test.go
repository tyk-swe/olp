package connectors_test

import (
	"slices"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

func TestConfigSupportsOnlyTheOperationsItsProfileServes(t *testing.T) {
	t.Parallel()
	openAI := direct(connectors.KindOpenAI, "openai-chat", "https://api.openai.com/v1")
	proxied := direct(connectors.KindOpenAI, "openai-chat", "https://openai.example/v1")
	compatible := direct(connectors.KindOpenAICompatible, "compatible-chat", "https://compatible.example/v1")
	anthropic := direct(connectors.KindAnthropic, "anthropic-messages", "https://anthropic.example")
	gemini := direct(connectors.KindGemini, "gemini-generation", "https://gemini.example/v1beta")
	geminiLive := direct(connectors.KindGemini, "gemini-live", "https://gemini.example/v1beta")
	fim := direct(connectors.KindOpenAICompatible, "mistral-fim", "https://mistral.example/v1")
	cohere := direct(connectors.KindOpenAICompatible, "cohere-v2", "https://cohere.example/compatibility/v1")
	groqBatches := direct(connectors.KindOpenAICompatible, "groq-files-batches", "https://groq.example/openai/v1")
	groqBatches.VendorID = "groq"
	groq := direct(connectors.KindOpenAICompatible, "compatible-chat", "https://groq.example/openai/v1")
	groq.VendorID = "groq"
	azureChat := azure("azure-legacy-chat")
	vertexGemini := vertex("vertex-gemini")
	vertexBatch := vertex("vertex-batch-prediction")
	converse := amazon(connectors.KindBedrock, "bedrock-converse")
	anthropicInvoke := amazon(connectors.KindBedrock, "bedrock-anthropic-invoke")
	knowledge := amazon(connectors.KindBedrock, "bedrock-knowledge-bases")
	sageMaker := amazon(connectors.KindSageMaker, "sagemaker-openai-chat")
	watsonx := connectors.Config{Kind: connectors.KindWatsonx, AuthMode: connectors.AuthIBMIAM, ProfileID: "watsonx-chat", ProfileRevision: connectors.ProfileRevision, CloudRegion: "us-south", CloudProject: vertexProject}

	cases := map[string]struct {
		config                   connectors.Config
		operation, surface, mode string
		want                     bool
	}{
		"openai streams generation":                     {openAI, "generation", "openai", "streaming", true},
		"openai translates anthropic generation":        {openAI, "generation", "anthropic", "unary", true},
		"openai serves webrtc realtime":                 {openAI, "realtime", "openai", "webrtc", true},
		"openai retains conversations":                  {openAI, "conversation", "openai", "unary", true},
		"openai serves batches":                         {openAI, "batch", "openai", "unary", true},
		"openai behind another endpoint has no batches": {proxied, "batch", "openai", "unary", false},
		"openai has no rerank":                          {openAI, "rerank", "openai", "unary", false},
		"openai has no native generation":               {openAI, "generation", "native", "unary", false},
		"openai has no anthropic batches":               {openAI, "batch", "anthropic", "unary", false},
		"compatible reranks":                            {compatible, "rerank", "openai", "unary", true},
		"responses profile refuses Messages":            {direct(connectors.KindOpenAICompatible, "compatible-responses", ""), "generation", "anthropic", "unary", false},
		"completions profile refuses Gemini":            {direct(connectors.KindOpenAICompatible, "tgi-completions", ""), "generation", "gemini", "unary", false},
		"compatible has no batches":                     {compatible, "batch", "openai", "unary", false},
		"compatible has no realtime":                    {compatible, "realtime", "openai", "realtime", false},
		"compatible retains no conversations":           {compatible, "conversation", "openai", "unary", false},
		"anthropic serves its own batches":              {anthropic, "batch", "anthropic", "unary", true},
		"anthropic retains skills":                      {anthropic, "skill", "anthropic", "unary", true},
		"anthropic has no embeddings":                   {anthropic, "embeddings", "openai", "unary", false},
		"anthropic has no openai batches":               {anthropic, "batch", "openai", "unary", false},
		"gemini serves its own batches":                 {gemini, "batch", "gemini", "unary", true},
		"gemini serves openai batches":                  {gemini, "batch", "openai", "unary", true},
		"gemini retains context caches":                 {gemini, "context_cache", "gemini", "unary", true},
		"gemini has no image generation":                {gemini, "image_generation", "openai", "unary", false},
		"gemini live serves realtime":                   {geminiLive, "realtime", "gemini", "realtime", true},
		"gemini live has no generation":                 {geminiLive, "generation", "gemini", "unary", false},
		"azure serves websocket realtime":               {azureChat, "realtime", "openai", "realtime", true},
		"azure has no webrtc realtime":                  {azureChat, "realtime", "openai", "webrtc", false},
		"azure retains fine tuning":                     {azureChat, "fine_tuning", "openai", "unary", true},
		"azure retains no conversations":                {azureChat, "conversation", "openai", "unary", false},
		"vertex streams gemini generation":              {vertexGemini, "generation", "gemini", "streaming", true},
		"vertex retains native tuning":                  {vertexGemini, "fine_tuning", "native", "unary", true},
		"vertex generates images":                       {vertexGemini, "image_generation", "openai", "unary", true},
		"vertex generation has no batch":                {vertexGemini, "batch", "native", "unary", false},
		"vertex batch serves native batches":            {vertexBatch, "batch", "native", "unary", true},
		"vertex batch has no generation":                {vertexBatch, "generation", "openai", "unary", false},
		"bedrock streams converse":                      {converse, "generation", "bedrock", "streaming", true},
		"bedrock counts tokens":                         {converse, "token_count", "bedrock", "unary", true},
		"bedrock converse has no invoke":                {converse, "bedrock_invoke", "bedrock", "unary", false},
		"bedrock anthropic invoke streams invoke":       {anthropicInvoke, "bedrock_invoke", "bedrock", "streaming", true},
		"bedrock anthropic invoke has no token count":   {anthropicInvoke, "token_count", "openai", "unary", false},
		"bedrock knowledge bases retrieve":              {knowledge, "retrieval", "openai", "unary", true},
		"bedrock knowledge bases have no generation":    {knowledge, "generation", "openai", "unary", false},
		"sagemaker streams chat":                        {sageMaker, "generation", "openai", "streaming", true},
		"sagemaker has no anthropic generation":         {sageMaker, "generation", "anthropic", "unary", false},
		"mistral fim streams native generation":         {fim, "generation", "native", "streaming", true},
		"mistral fim has no openai generation":          {fim, "generation", "openai", "unary", false},
		"cohere reranks natively":                       {cohere, "rerank", "native", "unary", true},
		"cohere has no openai generation":               {cohere, "generation", "openai", "unary", false},
		"groq files and batches serve batches":          {groqBatches, "batch", "openai", "unary", true},
		"groq files and batches have no embeddings":     {groqBatches, "embeddings", "openai", "unary", false},
		"groq compatible-chat transcribes":              {groq, "transcription", "openai", "unary", true},
		"groq compatible-chat has no embeddings":        {groq, "embeddings", "openai", "unary", false},
		"watsonx translates anthropic":                  {watsonx, "generation", "anthropic", "streaming", true},
		"watsonx has no embeddings":                     {watsonx, "embeddings", "openai", "unary", false},
		"no profile serves an unknown mode":             {openAI, "generation", "openai", "duplex", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := tc.config.Supports(tc.operation, tc.surface, tc.mode); got != tc.want {
				t.Errorf("Supports(%q, %q, %q) = %t, want %t", tc.operation, tc.surface, tc.mode, got, tc.want)
			}
		})
	}
}

func TestCompatibleTranslatedCapabilitiesFollowVendorAndProfile(t *testing.T) {
	t.Parallel()
	for _, vendor := range []string{"openai_compatible", "groq", "vllm", "jina", "cohere-native-v2"} {
		for _, profile := range []string{"compatible-chat"} {
			config := connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: vendor, ProfileID: profile, ProfileRevision: connectors.ProfileRevision}
			for _, surface := range []string{"anthropic", "gemini", "bedrock"} {
				t.Run(vendor+"/"+profile+"/"+surface, func(t *testing.T) {
					t.Parallel()
					chat := surface != "bedrock" && vendors.Speaks(vendor, "openai-chat") && vendors.Serves(vendor, "generation")
					counts := surface != "bedrock" && vendors.Serves(vendor, "token_count")
					for _, tc := range []struct {
						operation, mode string
						want            bool
					}{
						{"generation", "unary", chat},
						{"generation", "streaming", chat},
						{"generation", "async", false},
						{"token_count", "unary", counts},
						{"token_count", "streaming", false},
						{"embeddings", "unary", false},
					} {
						if got := config.Supports(tc.operation, surface, tc.mode); got != tc.want {
							t.Errorf("Supports(%q, %q, %q) = %t, want %t", tc.operation, surface, tc.mode, got, tc.want)
						}
					}
				})
			}
		}
	}
}

func TestFilesAndBatchesUseTheAdapterOfTheProviderThatServesThem(t *testing.T) {
	t.Parallel()
	reviewed := func(profile, vendor string) connectors.Config {
		c := direct(connectors.KindOpenAICompatible, profile, "https://vendor.example/v1")
		c.VendorID = vendor
		return c
	}
	cases := map[string]struct {
		config connectors.Config
		want   connectors.BatchAdapter
		served bool
	}{
		"openai":                         {direct(connectors.KindOpenAI, "openai-chat", "https://api.openai.com/v1"), connectors.BatchOpenAI, true},
		"openai behind another endpoint": {direct(connectors.KindOpenAI, "openai-chat", "https://openai.example/v1"), "", false},
		"azure":                          {azure("azure-legacy-chat"), connectors.BatchOpenAI, true},
		"gemini":                         {direct(connectors.KindGemini, "gemini-generation", "https://gemini.example/v1beta"), connectors.BatchGeminiManaged, true},
		"groq":                           {reviewed("groq-files-batches", "groq"), connectors.BatchOpenAI, true},
		"together":                       {reviewed("together-files-batches", "together"), connectors.BatchTogether, true},
		"mistral":                        {reviewed("mistral-files-batches", "mistral"), connectors.BatchMistral, true},
		"a profile on another vendor":    {reviewed("groq-files-batches", "together"), "", false},
		"an unreviewed compatible":       {reviewed("compatible-chat", ""), "", false},
		"anthropic":                      {direct(connectors.KindAnthropic, "anthropic-messages", "https://anthropic.example"), "", false},
		"vertex generation":              {vertex("vertex-gemini"), "", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, served := tc.config.FilesBatchesAdapter()
			if got != tc.want || served != tc.served {
				t.Errorf("adapter = %q, %t, want %q, %t", got, served, tc.want, tc.served)
			}
		})
	}
}

func TestAVendorsBatchesAreServedOnlyThroughTheAPIItsContractNames(t *testing.T) {
	t.Parallel()
	profiles := connectors.Profiles()
	for _, contract := range vendors.All() {
		if contract.Connector != string(connectors.KindOpenAICompatible) {
			continue
		}
		var adapters []connectors.BatchAdapter
		for _, p := range profiles {
			c := connectors.Config{Kind: connectors.KindOpenAICompatible, ProfileID: p.ID, ProfileRevision: p.Revision, VendorID: contract.ID}
			adapter, served := c.FilesBatchesAdapter()
			if served != c.Supports("batch", "openai", "unary") {
				t.Errorf("%s on %s has a batch adapter = %t and serves batches = %t", contract.ID, p.ID, served, !served)
			}
			if !served {
				continue
			}
			adapters = append(adapters, adapter)
			for _, operation := range contract.BatchOperations {
				if !c.Supports(operation, "openai", "unary") {
					t.Errorf("%s on %s serves batches and not %s", contract.ID, p.ID, operation)
				}
			}
		}
		want := []connectors.BatchAdapter{}
		if contract.BatchAPI != "" {
			want = []connectors.BatchAdapter{connectors.BatchAdapter(contract.BatchAPI)}
		}
		if !slices.Equal(adapters, want) {
			t.Errorf("%s batch adapters = %v, want %v from its contract", contract.ID, adapters, want)
		}
		if _, refused := vendors.BatchRefusalFor(contract.ID); refused && len(adapters) > 0 {
			t.Errorf("%s refuses batches and is served them through %v", contract.ID, adapters)
		}
	}
}
