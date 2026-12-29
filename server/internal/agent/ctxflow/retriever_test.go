package ctxflow

import (
	"context"
	"strings"
	"testing"

	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/llm"
)

type stubContextSource struct {
	name    string
	packets []retrieval.ContextPacket
}

func (s *stubContextSource) Name() string { return s.name }

func (s *stubContextSource) Fetch(context.Context, retrieval.SearchOptions) ([]retrieval.ContextPacket, []retrieval.NearMissItem, error) {
	return s.packets, nil, nil
}

func (s *stubContextSource) Warmup(context.Context, *llm.Embedder) {}

func TestEventSourceNameMatchesTypeEvent(t *testing.T) {
	if TypeEvent != retrieval.EventSourceName {
		t.Fatalf("ctxflow.TypeEvent(%q) must equal retrieval.EventSourceName(%q)", TypeEvent, retrieval.EventSourceName)
	}
}

func TestRetrieve_PreservesEventOrder(t *testing.T) {
	src := &stubContextSource{name: retrieval.EventSourceName, packets: []retrieval.ContextPacket{
		{ID: "sticky", Type: TypeEvent, Score: 0, Meta: retrieval.EventMeta{
			EventID: "sticky", Mode: retrieval.EventModeFull,
		}},
		{ID: "fresh", Type: TypeEvent, Score: 0.9, Meta: retrieval.EventMeta{
			EventID: "fresh", Mode: retrieval.EventModeIndex,
		}},
	}}
	r := NewContextRetriever([]retrieval.ContextSource{src}, nil)
	res, err := r.Retrieve(context.Background(), retrieval.SearchOptions{
		Embedding: []float64{1},
		Event:     retrieval.SourceConfig{Threshold: 0.5, Limit: 20},
	})
	if err != nil {
		t.Fatalf("retrieve: %v", err)
	}
	got := res.Packets[TypeEvent]
	if len(got) != 2 || got[0].ID != "sticky" || got[1].ID != "fresh" {
		t.Fatalf("event order must be preserved (no score re-sort), got %+v", got)
	}
}

type embedFreeStubSource struct {
	name          string
	packets       []retrieval.ContextPacket
	nearMiss      []retrieval.NearMissItem
	err           error
	embeddingFree bool
	panicOnFetch  bool
	calls         int
	gotOpts       retrieval.SearchOptions
}

func (s *embedFreeStubSource) Name() string                          { return s.name }
func (s *embedFreeStubSource) EmbeddingFree() bool                   { return s.embeddingFree }
func (s *embedFreeStubSource) Warmup(context.Context, *llm.Embedder) {}
func (s *embedFreeStubSource) Fetch(_ context.Context, opts retrieval.SearchOptions) ([]retrieval.ContextPacket, []retrieval.NearMissItem, error) {
	s.calls++
	s.gotOpts = opts
	if s.panicOnFetch {
		panic("fetch panic")
	}
	return s.packets, s.nearMiss, s.err
}

type nonFreeStubSource struct {
	name  string
	calls int
}

func (s *nonFreeStubSource) Name() string { return s.name }
func (s *nonFreeStubSource) Fetch(context.Context, retrieval.SearchOptions) ([]retrieval.ContextPacket, []retrieval.NearMissItem, error) {
	s.calls++
	return []retrieval.ContextPacket{{ID: "should-not-run", Type: TypeMemory}}, nil, nil
}
func (s *nonFreeStubSource) Warmup(context.Context, *llm.Embedder) {}

func TestRetrieve_EmptyEmbeddingRunsOnlyEmbeddingFreeSources(t *testing.T) {
	freeOn := &embedFreeStubSource{name: "person", embeddingFree: true, packets: []retrieval.ContextPacket{
		{ID: "", Type: TypePerson, Score: 0, Text: "空 id 人物包"},
		{ID: "p1", Type: TypePerson, Score: 0.1, Text: "低分先注入"},
		{ID: "p2", Type: TypePerson, Score: 0.9, Text: "高分人物包"},
	}, nearMiss: []retrieval.NearMissItem{{ID: "nm1", Text: "被过滤的候选", VectorScore: 0.2, Reason: "below_threshold"}}}
	freeOff := &embedFreeStubSource{name: "off", embeddingFree: false, packets: []retrieval.ContextPacket{{ID: "x", Type: TypeMemory}}}
	plain := &nonFreeStubSource{name: "memory"}
	r := NewContextRetriever([]retrieval.ContextSource{freeOn, freeOff, plain}, nil)
	res, err := r.Retrieve(context.Background(), retrieval.SearchOptions{Query: "常勇"})
	if err != nil {
		t.Fatalf("retrieve: %v", err)
	}
	if freeOn.calls != 1 || freeOff.calls != 0 || plain.calls != 0 {
		t.Fatalf("only free on source should run: on=%d off=%d plain=%d", freeOn.calls, freeOff.calls, plain.calls)
	}
	if res == nil || len(res.Packets[TypePerson]) != 3 {
		t.Fatalf("embedding-free packets should be returned: %+v", res)
	}
	// Person packets keep source order (no score re-sort), empty ID passes through unchanged.
	got := res.Packets[TypePerson]
	if got[0].ID != "" || got[1].ID != "p1" || got[2].ID != "p2" {
		t.Fatalf("person packet order must be preserved, got %+v", got)
	}
	// defaults filled for free path too.
	if freeOn.gotOpts.Memory.Limit != DefaultRetrieveConfig().Memory.Limit || freeOn.gotOpts.Memory.Threshold != DefaultRetrieveConfig().Memory.Threshold {
		t.Errorf("defaults not filled in empty-embedding path: %+v", freeOn.gotOpts.Memory)
	}
	if len(res.Trace.Providers) != 1 || res.Trace.Providers[0].Name != "person" {
		t.Fatalf("trace should only include active free source: %+v", res.Trace.Providers)
	}
	traceItems := res.Trace.Providers[0].Items
	if len(traceItems) != 4 {
		t.Fatalf("trace should include packets + nearMiss, got %+v", traceItems)
	}
	if traceItems[3].DiscardReason != "below_threshold" || traceItems[3].Score != 0.2 {
		t.Errorf("nearMiss trace item wrong: %+v", traceItems[3])
	}
}

func TestRetrieve_EmptyEmbeddingNoFreeSourceReturnsEmpty(t *testing.T) {
	plain := &nonFreeStubSource{name: "memory"}
	off := &embedFreeStubSource{name: "off", embeddingFree: false}
	r := NewContextRetriever([]retrieval.ContextSource{plain, off}, nil)
	res, err := r.Retrieve(context.Background(), retrieval.SearchOptions{Query: "x"})
	if err != nil {
		t.Fatalf("retrieve: %v", err)
	}
	if res == nil || len(res.Packets) != 0 || res.Trace != nil {
		t.Fatalf("no embedding-free source should return empty result: %+v", res)
	}
	if plain.calls != 0 || off.calls != 0 {
		t.Fatalf("non-free sources must not be fetched: plain=%d off=%d", plain.calls, off.calls)
	}
	// empty source list too.
	if res2, err := NewContextRetriever(nil, nil).Retrieve(context.Background(), retrieval.SearchOptions{}); err != nil || res2 == nil || len(res2.Packets) != 0 {
		t.Fatalf("empty sources retrieve wrong: %+v err=%v", res2, err)
	}
}

func TestRetrieve_EmbeddingFreeErrorDoesNotBlockOthers(t *testing.T) {
	errSrc := &embedFreeStubSource{name: "err", embeddingFree: true, err: context.DeadlineExceeded}
	emptySrc := &embedFreeStubSource{name: "empty", embeddingFree: true}
	okSrc := &embedFreeStubSource{name: "ok", embeddingFree: true, packets: []retrieval.ContextPacket{
		{ID: "p1", Type: TypePerson, Text: "ok"},
		{ID: "m1", Type: TypeMemory, Score: 0.1, Text: "低"},
		{ID: "m2", Type: TypeMemory, Score: 0.9, Text: "高"},
	}}
	r := NewContextRetriever([]retrieval.ContextSource{errSrc, emptySrc, okSrc}, nil)
	res, err := r.Retrieve(context.Background(), retrieval.SearchOptions{})
	if err != nil {
		t.Fatalf("source error must not fail retrieve: %v", err)
	}
	if len(res.Packets[TypePerson]) != 1 || res.Packets[TypePerson][0].ID != "p1" {
		t.Fatalf("ok source packets missing: %+v", res.Packets)
	}
	// memory packets sorted by score desc.
	mems := res.Packets[TypeMemory]
	if len(mems) != 2 || mems[0].ID != "m2" || mems[1].ID != "m1" {
		t.Fatalf("memory sort wrong: %+v", mems)
	}
	if len(res.Trace.Providers) != 3 {
		t.Fatalf("all active sources should be traced: %+v", res.Trace.Providers)
	}
	byName := map[string]ProviderTrace{}
	for _, p := range res.Trace.Providers {
		byName[p.Name] = p
	}
	if byName["err"].Error == "" || byName["err"].Type != "search" || byName["err"].Input == nil {
		t.Errorf("error provider trace wrong: %+v", byName["err"])
	}
	if len(byName["empty"].Items) != 0 || byName["empty"].Error != "" {
		t.Errorf("empty provider trace wrong: %+v", byName["empty"])
	}
}

func TestRetrieve_PanicAndLongTraceTruncation(t *testing.T) {
	long := make([]rune, 140)
	for i := range long {
		long[i] = '长'
	}
	src := &embedFreeStubSource{name: "ok", embeddingFree: true,
		packets: []retrieval.ContextPacket{{ID: "p1", Type: TypePerson, Text: string(long)}}}
	panicSrc := &embedFreeStubSource{name: "panic", embeddingFree: true, panicOnFetch: true}
	r := NewContextRetriever([]retrieval.ContextSource{panicSrc, src}, nil)
	res, err := r.Retrieve(context.Background(), retrieval.SearchOptions{Embedding: []float64{1}})
	if err != nil {
		t.Fatalf("retrieve: %v", err)
	}
	for _, p := range res.Trace.Providers {
		if p.Name == "panic" {
			if p.Error == "" || !strings.Contains(p.Error, "fetch panic") {
				t.Errorf("panic trace wrong: %+v", p)
			}
		}
		if p.Name == "ok" && len(p.Items) == 1 {
			if n := len([]rune(p.Items[0].Text)); n != 123 || !strings.HasSuffix(p.Items[0].Text, "...") {
				t.Errorf("long trace text should truncate to 120+...: len=%d", n)
			}
		}
	}
}
