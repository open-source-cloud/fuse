package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"sync"
)

// Receipt collects what a backend said a call used, read from its HTTP responses. adk-go passes on
// neither the cost OpenRouter reports nor the tokens of an answer it cannot parse, and both are billed.
type Receipt struct {
	mu     sync.Mutex
	bill   Bill
	parent *Receipt
}

// Bill is the usage of one or more HTTP responses.
type Bill struct {
	Usage
	// CostUSD is the price the backend reported. It only counts when CostReported is true.
	CostUSD      float64
	CostReported bool
}

type receiptKey struct{}

// WithReceipt returns a context whose model calls are written to the returned receipt. Backends that
// speak their own protocol, Anthropic and Gemini, write nothing. A receipt already in the context goes on
// collecting too.
func WithReceipt(ctx context.Context) (context.Context, *Receipt) {
	parent, _ := ctx.Value(receiptKey{}).(*Receipt)
	r := &Receipt{parent: parent}
	return context.WithValue(ctx, receiptKey{}, r), r
}

// Take returns what was collected since the last call.
func (r *Receipt) Take() Bill {
	r.mu.Lock()
	defer r.mu.Unlock()
	bill := r.bill
	r.bill = Bill{}
	return bill
}

func (r *Receipt) add(b Bill) {
	if r.parent != nil {
		r.parent.add(b)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bill.Add(b.Usage)
	r.bill.CostUSD += b.CostUSD
	r.bill.CostReported = r.bill.CostReported || b.CostReported
}

// receiptTransport fills in the receipt of a request's context. Without one it does nothing.
type receiptTransport struct {
	base http.RoundTripper
}

// RoundTrip sends the request and reads the usage of a JSON answer.
func (t receiptTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	receipt, wanted := req.Context().Value(receiptKey{}).(*Receipt)
	if err != nil || !wanted || resp.StatusCode != http.StatusOK || !isJSON(resp.Header) {
		return resp, err
	}
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	receipt.add(readBill(raw))
	return resp, nil
}

func isJSON(h http.Header) bool {
	mediaType, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	return err == nil && mediaType == "application/json"
}

// readBill reads the usage object of a Chat Completions or an OpenRouter decisions response.
func readBill(raw []byte) Bill {
	var body struct {
		Usage struct {
			PromptTokens     int      `json:"prompt_tokens"`
			CompletionTokens int      `json:"completion_tokens"`
			TotalTokens      int      `json:"total_tokens"`
			InputTokens      int      `json:"input_tokens"`
			OutputTokens     int      `json:"output_tokens"`
			Cost             *float64 `json:"cost"`
			OwnKey           bool     `json:"is_byok"`
			CostDetails      struct {
				Upstream float64 `json:"upstream_inference_cost"`
			} `json:"cost_details"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return Bill{}
	}
	u := body.Usage
	prompt := u.PromptTokens + u.InputTokens
	// Some backends leave reasoning out of completion_tokens but count it in the total.
	completion := max(u.CompletionTokens+u.OutputTokens, u.TotalTokens-prompt)
	bill := Bill{Usage: Usage{PromptTokens: prompt, CompletionTokens: completion, TotalTokens: prompt + completion}}
	if u.Cost != nil {
		bill.CostUSD, bill.CostReported = *u.Cost, true
		if u.OwnKey {
			// With the customer's own key, cost is only OpenRouter's fee and the backend bills the rest.
			bill.CostUSD += u.CostDetails.Upstream
		}
	}
	return bill
}
