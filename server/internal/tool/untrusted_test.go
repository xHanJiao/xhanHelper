package tool

import (
	"encoding/json"
	"strings"
	"testing"
	"xhan-helper/internal/logging/logtest"
)

func TestResultBoolFlag_LogsParseFailure(t *testing.T) {
	buf := logtest.Capture(t)

	if ResultBoolFlag(&Result{Success: true, Data: json.RawMessage(`{"untrusted":true}`)}, "untrusted") != true {
		t.Fatal("true flag should parse")
	}
	if buf.Len() != 0 {
		t.Fatalf("valid parse should not log: %s", buf.String())
	}
	if ResultBoolFlag(&Result{Success: true, Data: json.RawMessage(`not-json`)}, "untrusted") {
		t.Fatal("malformed JSON should return false")
	}
	if !strings.Contains(buf.String(), "ResultBoolFlag") || !strings.Contains(buf.String(), "decode result data failed") {
		t.Fatalf("malformed JSON must be logged: %s", buf.String())
	}
	buf.Reset()
	if ResultBoolFlag(&Result{Success: true, Data: json.RawMessage(`{"untrusted":"yes"}`)}, "untrusted") {
		t.Fatal("non-bool field should return false")
	}
	if !strings.Contains(buf.String(), "field is not bool") {
		t.Fatalf("type mismatch must be logged: %s", buf.String())
	}
	if ResultBoolFlag(nil, "untrusted") || ResultBoolFlag(&Result{}, "untrusted") {
		t.Fatal("nil/empty data should be false without panic")
	}
}

func TestUntrustedContentSource_BadTaskArgsLogged(t *testing.T) {
	buf := logtest.Capture(t)

	if UntrustedContentSource(ToolCall{Tool: "task", Function: "run", Args: json.RawMessage(`{bad`)}) {
		t.Fatal("bad args must not be treated as untrusted source")
	}
	if !strings.Contains(buf.String(), "task args parse failed") {
		t.Fatalf("bad task args parse error must be logged: %s", buf.String())
	}
}
