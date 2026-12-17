package tool

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"testing"
)

func TestLoggingWrapper_SummaryOnlyNoBody(t *testing.T) {
	secret := strings.Repeat("网页正文敏感内容", 200)
	inner := &governanceStubTool{
		name: "web", fns: stubSchema("fetch"),
		run: func(*ExecuteContext, string, json.RawMessage) *Result {
			return &Result{
				Success: true,
				Data:    json.RawMessage(`{"raw_id":"raw-42","content":"` + secret + `"}`),
				Writes:  []WorkerWrite{{Kind: "document", ID: "d1", Action: "created"}},
			}
		},
	}
	var buf bytes.Buffer
	w := NewLoggingWrapper(inner, log.New(&buf, "", 0))
	res := w.Execute(&ExecuteContext{}, "fetch", json.RawMessage(`{"url":"https://e.com"}`))
	if !res.Success {
		t.Fatal("expected success")
	}
	out := buf.String()
	for _, want := range []string{
		"web.fetch", "INPUT", "OUTPUT",
		"success=true", "data_bytes=", "data_runes=", "raw_id=raw-42", "writes=1", `error=""`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "网页正文敏感内容") {
		t.Errorf("result body must not be logged:\n%s", out)
	}

	// 失败结果只打 error 摘要，不打正文
	failInner := &governanceStubTool{
		name: "demo", fns: stubSchema("f"),
		run: func(*ExecuteContext, string, json.RawMessage) *Result {
			return &Result{Success: false, Error: "boom_" + strings.Repeat("x", 50)}
		},
	}
	buf.Reset()
	NewLoggingWrapper(failInner, log.New(&buf, "", 0)).Execute(&ExecuteContext{}, "f", nil)
	if !strings.Contains(buf.String(), "success=false") || !strings.Contains(buf.String(), `error="boom_`) {
		t.Errorf("failure summary wrong: %s", buf.String())
	}

	// Data 非 JSON 对象：不报错、raw_id 为空
	buf.Reset()
	plainInner := &governanceStubTool{
		name: "demo", fns: stubSchema("f"),
		run: func(*ExecuteContext, string, json.RawMessage) *Result {
			return &Result{Success: true, Data: json.RawMessage(`[1,2,3]`)}
		},
	}
	NewLoggingWrapper(plainInner, log.New(&buf, "", 0)).Execute(&ExecuteContext{}, "f", nil)
	if !strings.Contains(buf.String(), "raw_id= ") && !strings.Contains(buf.String(), "raw_id=\n") && !strings.Contains(buf.String(), "raw_id= ") {
		// 格式里是 raw_id=%s writes=...，空串会紧跟空格
		if !strings.Contains(buf.String(), "raw_id= writes=") {
			t.Errorf("non-object data should yield empty raw_id: %s", buf.String())
		}
	}

	// 坏 JSON（以 { 开头）：记录 probe 失败日志，但不影响返回结果
	buf.Reset()
	badInner := &governanceStubTool{
		name: "demo", fns: stubSchema("f"),
		run: func(*ExecuteContext, string, json.RawMessage) *Result {
			return &Result{Success: true, Data: json.RawMessage(`{bad`)}
		},
	}
	res = NewLoggingWrapper(badInner, log.New(&buf, "", 0)).Execute(&ExecuteContext{}, "f", nil)
	if !res.Success {
		t.Fatal("bad data shape should not fail business call")
	}
	if !strings.Contains(buf.String(), "raw_id probe failed") {
		t.Errorf("bad JSON summary probe should be logged: %s", buf.String())
	}
}
