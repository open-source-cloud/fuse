package llm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestReceiptInsideAnother(t *testing.T) {
	outerCtx, outer := WithReceipt(context.Background())
	_, inner := WithReceipt(outerCtx)

	inner.add(Bill{CostUSD: 1, CostReported: true})
	assert.InDelta(t, 1, inner.Take().CostUSD, 0)
	inner.add(Bill{CostUSD: 2, CostReported: true})

	assert.InDelta(t, 3, outer.Take().CostUSD, 0, "taking the inner receipt leaves the outer one")
}
