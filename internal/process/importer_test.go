package process

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const sampleOTRSExportYAML = `---
Activities:
  Activity-Triage:
    ActivityDialogs:
      - ActivityDialog-Intake
    Config:
      ActivityDialog:
        '1': ActivityDialog-Intake
    EntityID: Activity-Triage
    Name: Triage
  Activity-Review:
    EntityID: Activity-Review
    Name: Review
    Config:
      ActivityDialog: []
  Activity-Done:
    EntityID: Activity-Done
    Name: Done
    Config:
      ActivityDialog: []
ActivityDialogs:
  ActivityDialog-Intake:
    EntityID: ActivityDialog-Intake
    Name: Intake Dialog
    Config:
      DescriptionShort: Initial triage dialog
      SubmitButtonText: Submit
      Interface:
        - AgentInterface
Transitions:
  Transition-Approve:
    EntityID: Transition-Approve
    Name: Approve
    Config:
      ConditionLinking: and
      Condition: {}
  Transition-FastTrack:
    EntityID: Transition-FastTrack
    Name: Fast-Track
    Config:
      ConditionLinking: and
      Condition: {}
  Transition-Complete:
    EntityID: Transition-Complete
    Name: Complete
    Config:
      ConditionLinking: and
      Condition: {}
TransitionActions:
  TransitionAction-Note:
    EntityID: TransitionAction-Note
    Name: Add Approval Note
    Config:
      Module: Kernel::System::ProcessManagement::TransitionAction::TicketArticleCreate
      Config:
        Subject: Approved
Process:
  EntityID: Process-IncidentTriage
  Name: Incident Triage
  StateEntityID: S1
  Layout:
    Activity-Triage:
      Left: '100'
      Top: '120'
    Activity-Review:
      Left: '360'
      Top: '120'
    Activity-Done:
      Left: '620'
      Top: '120'
  Config:
    Description: Three-stage incident triage workflow
    StartActivity: Activity-Triage
    StartActivityDialog: ActivityDialog-Intake
    Path:
      Activity-Triage:
        Transition-Approve:
          ActivityEntityID: Activity-Review
          TransitionAction:
            - TransitionAction-Note
        Transition-FastTrack:
          ActivityEntityID: Activity-Done
      Activity-Review:
        Transition-Complete:
          ActivityEntityID: Activity-Done
`

func TestParseOTRSExport_ValidYAMLAndJSON(t *testing.T) {
	exp, warnings, err := ParseOTRSExport([]byte(sampleOTRSExportYAML))
	require.NoError(t, err)
	assert.Empty(t, warnings)
	assert.Equal(t, "Process-IncidentTriage", exp.Process.EntityID)
	assert.Equal(t, "Incident Triage", exp.Process.Name)
	assert.Equal(t, StateActive, exp.Process.StateEntityID)
	assert.Equal(t, "Activity-Triage", exp.Process.Config.StartActivity)
	assert.Len(t, exp.Activities, 3)
	assert.Len(t, exp.ActivityDialogs, 1)
	assert.Len(t, exp.Transitions, 3)
	assert.Len(t, exp.TransitionActions, 1)

	jsonInput := `{
		"Process": {
			"EntityID": "Process-JSON",
			"Name": "JSON Workflow",
			"State": "Active",
			"Config": {
				"StartActivity": "A1",
				"Path": {
					"A1": {
						"T1": {"ActivityEntityID": "A2"}
					}
				}
			}
		},
		"Activities": [
			{"EntityID": "A1", "Name": "Start"},
			{"EntityID": "A2", "Name": "Finish"}
		],
		"Transitions": [
			{"EntityID": "T1", "Name": "Advance"}
		]
	}`
	expJSON, warningsJSON, err := ParseOTRSExport([]byte(jsonInput))
	require.NoError(t, err)
	assert.Empty(t, warningsJSON)
	assert.Equal(t, "Process-JSON", expJSON.Process.EntityID)
	assert.Equal(t, StateActive, expJSON.Process.StateEntityID)
	assert.Equal(t, "Finish", expJSON.Activities["A2"].Name)
}

func TestParseOTRSExport_ValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "missing start activity",
			yaml: `
Process:
  EntityID: P1
  Name: Broken
  StateEntityID: S1
  Config: {}
Activities: {}
`,
		},
		{
			name: "unknown start activity",
			yaml: `
Process:
  EntityID: P1
  Name: Broken
  StateEntityID: S1
  Config:
    StartActivity: Activity-Missing
Activities:
  Activity-1:
    EntityID: Activity-1
    Name: One
`,
		},
		{
			name: "broken path target activity",
			yaml: `
Process:
  EntityID: P1
  Name: Broken
  StateEntityID: S1
  Config:
    StartActivity: Activity-1
    Path:
      Activity-1:
        Transition-1:
          ActivityEntityID: Activity-Missing
Activities:
  Activity-1:
    EntityID: Activity-1
    Name: One
Transitions:
  Transition-1:
    EntityID: Transition-1
    Name: Go
`,
		},
		{
			name: "invalid state entity id",
			yaml: `
Process:
  EntityID: P1
  Name: Broken
  StateEntityID: S99
  Config:
    StartActivity: Activity-1
Activities:
  Activity-1:
    EntityID: Activity-1
    Name: One
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ParseOTRSExport([]byte(tc.yaml))
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrInvalidProcessExport)
		})
	}
}
