# Process Designer Plugin

First-party Apache-2.0 open-source WASM plugin for GoatFlow providing:

- **Form-based CRUD with server-side validation** for OTRS-compatible `pm_process`, `pm_activity`, `pm_activity_dialog`, `pm_transition`, and `pm_transition_action` definitions stored in canonical YAML.
- **Visual Drag-and-Drop Process Designer** supporting palette activity drop, free canvas node repositioning with optional 20px grid snapping, drag-to-connect transition wiring from output ports, inline edge/node inspection and editing, BFS auto-layout, undo/redo, and persistent `pm_process.layout` coordinates (`POST /api/plugins/process-designer/processes/:entity_id/canvas`).
- **Referential integrity guards** preventing deletion of activities, dialogs, transitions, or actions referenced by a workflow.

## Building

```bash
./build.sh
```
