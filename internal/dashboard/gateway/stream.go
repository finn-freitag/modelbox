package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/finn-freitag/modelbox/internal/dashboard/store"
)

// ollamaMessage is a chat message in ollama's native format.
type ollamaMessage struct {
	Role      string           `json:"role"`
	Content   string           `json:"content"`
	Thinking  string           `json:"thinking,omitempty"`
	Images    []string         `json:"images,omitempty"`
	ToolCalls []ollamaToolCall `json:"tool_calls,omitempty"`
	ToolName  string           `json:"tool_name,omitempty"`
}

type ollamaToolCall struct {
	ID       string `json:"id,omitempty"`
	Function struct {
		Index     *int            `json:"index,omitempty"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

// ollamaChunk is one NDJSON line (or the full non-streamed response) of
// /api/chat or /api/generate.
type ollamaChunk struct {
	Model              string         `json:"model"`
	CreatedAt          string         `json:"created_at"`
	Message            *ollamaMessage `json:"message,omitempty"`
	Response           string         `json:"response"`
	Thinking           string         `json:"thinking"`
	Done               bool           `json:"done"`
	DoneReason         string         `json:"done_reason"`
	TotalDuration      int64          `json:"total_duration"`
	LoadDuration       int64          `json:"load_duration"`
	PromptEvalCount    int64          `json:"prompt_eval_count"`
	PromptEvalDuration int64          `json:"prompt_eval_duration"`
	EvalCount          int64          `json:"eval_count"`
	EvalDuration       int64          `json:"eval_duration"`
	Error              string         `json:"error"`
}

// Usage is the token usage in API responses.
type usageView struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

func (c *ollamaChunk) usage() usageView {
	return usageView{PromptTokens: c.PromptEvalCount, CompletionTokens: c.EvalCount, TotalTokens: c.PromptEvalCount + c.EvalCount}
}

type timingsView struct {
	TotalMS      float64 `json:"total_ms"`
	LoadMS       float64 `json:"load_ms"`
	PromptEvalMS float64 `json:"prompt_eval_ms"`
	EvalMS       float64 `json:"eval_ms"`
}

func (c *ollamaChunk) timings() timingsView {
	ms := func(ns int64) float64 { return float64(ns) / 1e6 }
	return timingsView{TotalMS: ms(c.TotalDuration), LoadMS: ms(c.LoadDuration), PromptEvalMS: ms(c.PromptEvalDuration), EvalMS: ms(c.EvalDuration)}
}

// UpstreamStreamError is an error reported inside an NDJSON stream.
type UpstreamStreamError struct{ Message string }

func (e *UpstreamStreamError) Error() string { return "upstream: " + e.Message }

// ErrStreamTruncated is returned when the stream ends without a done chunk.
var ErrStreamTruncated = errors.New("upstream closed the stream before completion")

const maxLine = 8 << 20

type lineResult struct {
	chunk *ollamaChunk
	err   error
}

// pump reads NDJSON chunks from body, calling onChunk for each until it
// returns stop, a done chunk arrives, the stream errors or ctx ends. While
// waiting, onKeepAlive is called every ka (if > 0). Closing body (by the
// caller cancelling the upstream request) unblocks the reader goroutine.
func pump(ctx context.Context, body io.Reader, ka time.Duration, onChunk func(*ollamaChunk) error, onKeepAlive func() error) error {
	lines := make(chan lineResult, 4)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		sc := bufio.NewScanner(body)
		sc.Buffer(make([]byte, 64<<10), maxLine)
		for sc.Scan() {
			b := sc.Bytes()
			if len(b) == 0 {
				continue
			}
			var c ollamaChunk
			res := lineResult{chunk: &c}
			if err := json.Unmarshal(b, &c); err != nil {
				res = lineResult{err: fmt.Errorf("invalid upstream stream line: %w", err)}
			}
			select {
			case lines <- res:
			case <-stop:
				return
			}
			if res.err != nil {
				return
			}
		}
		err := sc.Err()
		if err == nil {
			err = io.EOF
		}
		select {
		case lines <- lineResult{err: err}:
		case <-stop:
		}
	}()
	var tick <-chan time.Time
	if ka > 0 && onKeepAlive != nil {
		t := time.NewTicker(ka)
		defer t.Stop()
		tick = t.C
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick:
			if err := onKeepAlive(); err != nil {
				return err
			}
		case l := <-lines:
			if l.err != nil {
				if errors.Is(l.err, io.EOF) {
					return ErrStreamTruncated
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return l.err
			}
			if l.chunk.Error != "" {
				return &UpstreamStreamError{Message: l.chunk.Error}
			}
			if err := onChunk(l.chunk); err != nil {
				return err
			}
			if l.chunk.Done {
				return nil
			}
		}
	}
}

// eventWriter writes flushed SSE or NDJSON output.
type eventWriter struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

func newEventWriter(w http.ResponseWriter, contentType string) *eventWriter {
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	h.Del("Content-Length")
	w.WriteHeader(http.StatusOK)
	ew := &eventWriter{w: w, rc: http.NewResponseController(w)}
	_ = ew.rc.Flush()
	return ew
}

func (e *eventWriter) raw(b []byte) error {
	if _, err := e.w.Write(b); err != nil {
		return err
	}
	if err := e.rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

func (e *eventWriter) sse(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return e.raw(append(append([]byte("data: "), b...), '\n', '\n'))
}

func (e *eventWriter) ndjson(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return e.raw(append(b, '\n'))
}

// streamErrorMessage turns a stream failure into a client-facing message.
func streamErrorMessage(err error) (msg, code string) {
	var ue *UpstreamStreamError
	switch {
	case errors.As(err, &ue):
		m := ue.Message
		m = store.TruncateUTF8(m, 500)
		return "model backend error: " + m, "upstream_error"
	case errors.Is(err, context.DeadlineExceeded):
		return "request timed out", "upstream_timeout"
	case errors.Is(err, ErrStreamTruncated):
		return ErrStreamTruncated.Error(), "upstream_error"
	}
	return "stream failed", "upstream_error"
}

// ---------------------------------------------------------------- OpenAI SSE

type openAIStreamMeta struct {
	ID           string
	Model        string
	Created      int64
	IncludeUsage bool
	Object       string // chat.completion.chunk | text_completion
}

// streamOpenAIChat converts an ollama /api/chat NDJSON stream into OpenAI
// chat.completion.chunk SSE events. It returns token counts; err is non-nil
// if the stream did not complete (the error has already been reported to
// the client as a final data event, unless the client went away).
func streamOpenAIChat(ctx context.Context, w http.ResponseWriter, body io.Reader, meta openAIStreamMeta, ka time.Duration) (prompt, completion int64, err error) {
	ew := newEventWriter(w, "text/event-stream")
	chunk := func(delta map[string]any, finish any) map[string]any {
		return map[string]any{"id": meta.ID, "object": "chat.completion.chunk", "created": meta.Created, "model": meta.Model,
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
	}
	if err := ew.sse(chunk(map[string]any{"role": "assistant", "content": ""}, nil)); err != nil {
		return 0, 0, err
	}
	toolIndex := 0
	var final *ollamaChunk
	err = pump(ctx, body, ka, func(c *ollamaChunk) error {
		if c.Message != nil {
			delta := map[string]any{}
			if c.Message.Content != "" {
				delta["content"] = c.Message.Content
			}
			if c.Message.Thinking != "" {
				delta["reasoning"] = c.Message.Thinking
			}
			if len(c.Message.ToolCalls) > 0 {
				var tcs []any
				for _, tc := range c.Message.ToolCalls {
					tcs = append(tcs, openAIToolCall(tc, toolIndex, true))
					toolIndex++
				}
				delta["tool_calls"] = tcs
			}
			if len(delta) > 0 {
				if err := ew.sse(chunk(delta, nil)); err != nil {
					return err
				}
			}
		}
		if c.Done {
			final = c
		}
		return nil
	}, func() error { return ew.raw([]byte(": ping\n\n")) })
	if err != nil {
		if ctx.Err() == nil || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			msg, code := streamErrorMessage(err)
			_ = ew.sse(map[string]any{"error": map[string]any{"message": msg, "type": "server_error", "param": nil, "code": code}})
		}
		return 0, 0, err
	}
	finish := finishReason(final.DoneReason, toolIndex > 0)
	if err := ew.sse(chunk(map[string]any{}, finish)); err != nil {
		return final.PromptEvalCount, final.EvalCount, err
	}
	if meta.IncludeUsage {
		u := final.usage()
		if err := ew.sse(map[string]any{"id": meta.ID, "object": "chat.completion.chunk", "created": meta.Created, "model": meta.Model,
			"choices": []any{}, "usage": u}); err != nil {
			return u.PromptTokens, u.CompletionTokens, err
		}
	}
	return final.PromptEvalCount, final.EvalCount, ew.raw([]byte("data: [DONE]\n\n"))
}

// streamOpenAICompletion converts an ollama /api/generate stream into OpenAI
// text_completion SSE events.
func streamOpenAICompletion(ctx context.Context, w http.ResponseWriter, body io.Reader, meta openAIStreamMeta, ka time.Duration) (prompt, completion int64, err error) {
	ew := newEventWriter(w, "text/event-stream")
	ev := func(text string, finish any) map[string]any {
		return map[string]any{"id": meta.ID, "object": "text_completion", "created": meta.Created, "model": meta.Model,
			"choices": []any{map[string]any{"index": 0, "text": text, "finish_reason": finish, "logprobs": nil}}}
	}
	var final *ollamaChunk
	err = pump(ctx, body, ka, func(c *ollamaChunk) error {
		if c.Response != "" {
			if err := ew.sse(ev(c.Response, nil)); err != nil {
				return err
			}
		}
		if c.Done {
			final = c
		}
		return nil
	}, func() error { return ew.raw([]byte(": ping\n\n")) })
	if err != nil {
		if ctx.Err() == nil || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			msg, code := streamErrorMessage(err)
			_ = ew.sse(map[string]any{"error": map[string]any{"message": msg, "type": "server_error", "param": nil, "code": code}})
		}
		return 0, 0, err
	}
	if err := ew.sse(ev("", finishReason(final.DoneReason, false))); err != nil {
		return final.PromptEvalCount, final.EvalCount, err
	}
	if meta.IncludeUsage {
		if err := ew.sse(map[string]any{"id": meta.ID, "object": "text_completion", "created": meta.Created, "model": meta.Model,
			"choices": []any{}, "usage": final.usage()}); err != nil {
			return final.PromptEvalCount, final.EvalCount, err
		}
	}
	return final.PromptEvalCount, final.EvalCount, ew.raw([]byte("data: [DONE]\n\n"))
}

// ---------------------------------------------------------------- native NDJSON

// streamNative re-emits an ollama stream as normalized native NDJSON
// (NativeChatChunk / NativeGenerateChunk).
func streamNative(ctx context.Context, w http.ResponseWriter, body io.Reader, slug string, chat bool) (prompt, completion int64, err error) {
	ew := newEventWriter(w, "application/x-ndjson")
	var final *ollamaChunk
	err = pump(ctx, body, 0, func(c *ollamaChunk) error {
		out := map[string]any{"model": slug, "done": c.Done}
		if chat {
			m := nativeMessage(c.Message)
			out["message"] = m
		} else {
			out["response"] = c.Response
			if c.Thinking != "" {
				out["thinking"] = c.Thinking
			}
		}
		if c.Done {
			final = c
			out["done_reason"] = c.DoneReason
			out["usage"] = c.usage()
			out["timings"] = c.timings()
		}
		return ew.ndjson(out)
	}, nil)
	if err != nil {
		if ctx.Err() == nil || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			msg, code := streamErrorMessage(err)
			_ = ew.ndjson(map[string]any{"error": msg, "code": code})
		}
		return 0, 0, err
	}
	return final.PromptEvalCount, final.EvalCount, nil
}

// nativeMessage converts an ollama response message to the native API shape.
func nativeMessage(m *ollamaMessage) map[string]any {
	out := map[string]any{"role": "assistant", "content": ""}
	if m == nil {
		return out
	}
	if m.Role != "" {
		out["role"] = m.Role
	}
	out["content"] = m.Content
	if m.Thinking != "" {
		out["thinking"] = m.Thinking
	}
	if len(m.ToolCalls) > 0 {
		var tcs []any
		for i, tc := range m.ToolCalls {
			tcs = append(tcs, nativeToolCall(tc, i))
		}
		out["tool_calls"] = tcs
	}
	return out
}

func nativeToolCall(tc ollamaToolCall, i int) map[string]any {
	var args any = map[string]any{}
	if len(tc.Function.Arguments) > 0 {
		_ = json.Unmarshal(tc.Function.Arguments, &args)
	}
	id := tc.ID
	if id == "" {
		id = fmt.Sprintf("call_%d", i)
	}
	return map[string]any{"id": id, "type": "function", "function": map[string]any{"name": tc.Function.Name, "arguments": args}}
}

// openAIToolCall converts a tool call; arguments become a JSON string.
func openAIToolCall(tc ollamaToolCall, i int, withIndex bool) map[string]any {
	args := string(tc.Function.Arguments)
	if args == "" || args == "null" {
		args = "{}"
	}
	id := tc.ID
	if id == "" {
		id = fmt.Sprintf("call_%d", i)
	}
	out := map[string]any{"id": id, "type": "function", "function": map[string]any{"name": tc.Function.Name, "arguments": args}}
	if withIndex {
		out["index"] = i
	}
	return out
}

func finishReason(doneReason string, tools bool) string {
	switch {
	case tools:
		return "tool_calls"
	case doneReason == "length":
		return "length"
	}
	return "stop"
}
