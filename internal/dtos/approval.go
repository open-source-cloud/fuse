package dtos

import (
	"time"

	"github.com/open-source-cloud/fuse/internal/approval"
)

// ApprovalListResponse holds the human approvals of a workflow, oldest first.
type ApprovalListResponse struct {
	Approvals []ApprovalDTO `json:"approvals"`
}

// ApprovalDTO is one request a workflow made to people. The first answer decides it.
type ApprovalDTO struct {
	ID         string                 `json:"id"`
	ExecID     string                 `json:"execId"`
	Title      string                 `json:"title"`
	Status     string                 `json:"status"` // pending, approved, rejected or expired
	CreatedAt  time.Time              `json:"createdAt"`
	ExpiresAt  time.Time              `json:"expiresAt"`
	DecidedAt  *time.Time             `json:"decidedAt,omitempty"`
	DecidedBy  string                 `json:"decidedBy,omitempty"`
	Comment    string                 `json:"comment,omitempty"`
	Recipients []ApprovalRecipientDTO `json:"recipients"`
}

// ApprovalRecipientDTO is a person asked and whether the message to them was sent.
type ApprovalRecipientDTO struct {
	Channel    string     `json:"channel"` // email or whatsapp
	Address    string     `json:"address"`
	Name       string     `json:"name,omitempty"`
	NotifiedAt *time.Time `json:"notifiedAt,omitempty"`
	Error      string     `json:"error,omitempty"`
}

// ToApprovalListResponse converts approvals. The hashes of the link tokens are left out.
func ToApprovalListResponse(approvals []*approval.Approval) ApprovalListResponse {
	out := ApprovalListResponse{Approvals: make([]ApprovalDTO, 0, len(approvals))}
	for _, a := range approvals {
		dto := ApprovalDTO{
			ID:         a.ID,
			ExecID:     a.ExecID.String(),
			Title:      a.Title,
			Status:     string(a.Status),
			CreatedAt:  a.CreatedAt,
			ExpiresAt:  a.ExpiresAt,
			DecidedAt:  a.DecidedAt,
			Comment:    a.Comment,
			Recipients: make([]ApprovalRecipientDTO, 0, len(a.Recipients)),
		}
		if by := a.Decider(); by != nil {
			dto.DecidedBy = by.Address
		}
		for _, r := range a.Recipients {
			dto.Recipients = append(dto.Recipients, ApprovalRecipientDTO{
				Channel:    string(r.Channel),
				Address:    r.Address,
				Name:       r.Name,
				NotifiedAt: r.NotifiedAt,
				Error:      r.Error,
			})
		}
		out.Approvals = append(out.Approvals, dto)
	}
	return out
}
