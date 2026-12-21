# Process Designer Plugin (Basic)

First-party Apache-2.0 open-source WASM plugin for GoatFlow providing:

- **Form-based CRUD with server-side validation** for OTRS-compatible `pm_process`, `pm_activity`, `pm_activity_dialog`, `pm_transition`, and `pm_transition_action` definitions stored in canonical YAML.
- **Referential integrity guards** preventing deletion of activities, dialogs, transitions, or actions referenced by a workflow.
- **Read-only SVG Process Diagram** rendered directly from the stored `pm_process` definition, activity metadata, step SLAs, transition conditions, and transition actions with interactive node/edge inspection and zoom controls.

## Building

```bash
./build.sh
```
