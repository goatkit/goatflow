package history

import (
	"testing"

	"github.com/goatkit/goatflow/internal/models"
)

func TestNormalizeHistoryName_ProcessAndDynamicFields(t *testing.T) {
	tests := []struct {
		name  string
		entry models.TicketHistoryEntry
		want  string
	}{
		{
			name: "dynamic field set without previous value",
			entry: models.TicketHistoryEntry{
				HistoryType: "TicketDynamicFieldUpdate",
				Name:        "%%FieldName%%ProcessManagementProcessID%%Value%%Process-1%%OldValue%%",
			},
			want: "Dynamic field ProcessManagementProcessID set to Process-1",
		},
		{
			name: "dynamic field updated with old and new value",
			entry: models.TicketHistoryEntry{
				HistoryType: "TicketDynamicFieldUpdate",
				Name:        "%%FieldName%%ProcessManagementActivityID%%Value%%Activity-2%%OldValue%%Activity-1",
			},
			want: "Dynamic field ProcessManagementActivityID updated from Activity-1 to Activity-2",
		},
		{
			name: "process start human readable passes through",
			entry: models.TicketHistoryEntry{
				HistoryType: "ProcessStart",
				Name:        `Started process "Onboarding" at activity "Intake"`,
			},
			want: `Started process "Onboarding" at activity "Intake"`,
		},
		{
			name: "process step human readable passes through",
			entry: models.TicketHistoryEntry{
				HistoryType: "ProcessStep",
				Name:        `Process "Onboarding": Intake -> Approval (via Submit)`,
			},
			want: `Process "Onboarding": Intake -> Approval (via Submit)`,
		},
		{
			name: "process dialog submit human readable passes through",
			entry: models.TicketHistoryEntry{
				HistoryType: "ProcessDialogSubmit",
				Name:        `Process "Onboarding": submitted dialog "Intake Form" (Title, Article)`,
			},
			want: `Process "Onboarding": submitted dialog "Intake Form" (Title, Article)`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeHistoryName(tc.entry); got != tc.want {
				t.Fatalf("NormalizeHistoryName() = %q, want %q", got, tc.want)
			}
		})
	}
}
