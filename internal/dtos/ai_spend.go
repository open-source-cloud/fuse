package dtos

import (
	"time"

	"github.com/open-source-cloud/fuse/internal/spend"
)

type (
	// AISpendAmount is what model calls cost.
	AISpendAmount struct {
		CostUSD float64 `json:"costUsd" example:"1.25"`
		// UnpricedCalls counts the calls whose cost is unknown, which are not in costUsd.
		UnpricedCalls int64 `json:"unpricedCalls" example:"0"`
	}

	// AISpendItem is one line of the report.
	AISpendItem struct {
		// Key is a schema id, a day such as 2026-12-31, or a value of runMetadata.
		Key string `json:"key" example:"acme"`
		AISpendAmount
	}

	// AISpendResponse is what AI nodes spent in a period.
	AISpendResponse struct {
		From    string `json:"from" example:"2026-12-01"`
		To      string `json:"to" example:"2026-12-31"`
		GroupBy string `json:"groupBy" example:"meta.client"`
		// Total also has the runs without the value of groupBy, so it can be more than the items.
		Total AISpendAmount `json:"total"`
		Items []AISpendItem `json:"items"`
		// More tells that there are more items than the limit.
		More bool `json:"more"`
	}
)

// ToAISpendAmount converts an amount.
func ToAISpendAmount(a spend.Amount) AISpendAmount {
	return AISpendAmount{CostUSD: a.Cost.Float(), UnpricedCalls: a.Unpriced}
}

// ToAISpendResponse converts a report and the question it answers.
func ToAISpendResponse(q spend.ReportQuery, r spend.Report) AISpendResponse {
	groupBy := string(q.GroupBy)
	if q.GroupBy == spend.ByMetadata {
		groupBy = "meta." + q.GroupName
	}
	items := make([]AISpendItem, len(r.Groups))
	for i, g := range r.Groups {
		items[i] = AISpendItem{Key: g.Key, AISpendAmount: ToAISpendAmount(g.Amount)}
	}
	return AISpendResponse{
		From: q.From.Format(time.DateOnly), To: q.Until.AddDate(0, 0, -1).Format(time.DateOnly), GroupBy: groupBy,
		Total: ToAISpendAmount(r.Total), Items: items, More: r.More,
	}
}
