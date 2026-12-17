package llm

import (
	"errors"
	"testing"
)

func TestIsContextOverflowError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"400 context length", &StatusError{Code: 400, Body: `{"error":{"message":"This model's maximum context length is 128000"}}`}, true},
		{"413 too many tokens", &StatusError{Code: 413, Body: "too many tokens"}, true},
		{"400 input length", &StatusError{Code: 400, Body: "INPUT LENGTH exceeded"}, true},
		{"400 other param error", &StatusError{Code: 400, Body: "invalid temperature"}, false},
		{"500 context length not overflow handled", &StatusError{Code: 500, Body: "context length"}, false},
		{"429 not overflow", &StatusError{Code: 429, Body: "context length"}, false},
		{"plain error keyword", errors.New("context_length_exceeded"), true},
		{"plain unrelated", errors.New("rate limit"), false},
	}
	for _, c := range cases {
		if got := IsContextOverflowError(c.err); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
