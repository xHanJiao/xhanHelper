package agent

import (
	"context"
	"testing"

	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/llm"
)

type personTestCaptureSource struct {
	name    string
	packets []retrieval.ContextPacket
	calls   int
	gotOpts retrieval.SearchOptions
}

func (s *personTestCaptureSource) Name() string                          { return s.name }
func (s *personTestCaptureSource) EmbeddingFree() bool                   { return true }
func (s *personTestCaptureSource) Warmup(context.Context, *llm.Embedder) {}
func (s *personTestCaptureSource) Fetch(_ context.Context, opts retrieval.SearchOptions) ([]retrieval.ContextPacket, []retrieval.NearMissItem, error) {
	s.calls++
	s.gotOpts = opts
	return s.packets, nil, nil
}

func TestOrchestratorRun_SkipRetrievalPassesNilEmbeddingToRetriever(t *testing.T) {
	src := &personTestCaptureSource{name: retrieval.PersonSourceName, packets: []retrieval.ContextPacket{{
		ID: "p1", Type: ctxflow.TypePerson, Meta: retrieval.PersonMeta{PersonID: "p1", Name: "常勇"},
	}}}
	o := newTestOrchestrator(&mockMsgRepo{}, &mockConvRepo{})
	o.systemPromptBuilder = &captureBuildOptionsPB{}
	o.contextRetriever = ctxflow.NewContextRetriever([]retrieval.ContextSource{src}, nil)
	o.flashClient = &mockLLMClient{responses: []mockLLMResponse{{events: append(makeTextDeltas("ok"), makeDone())}}}

	events, err := o.Run(context.Background(), &RunRequest{
		UserID: "u1", ConversationID: "c1", UserMessageContent: "聊聊常勇",
		RawUserMessage: "聊聊常勇", SkipRetrieval: true,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for range events {
	}
	if src.calls != 1 {
		t.Fatalf("embedding-free source should still run when SkipRetrieval=true, calls=%d", src.calls)
	}
	if src.gotOpts.Embedding != nil {
		t.Fatalf("SkipRetrieval must pass nil embedding to Retrieve, got %v", src.gotOpts.Embedding)
	}
}
