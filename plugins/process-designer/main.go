//go:build tinygo.wasm

// Package main implements the first-party open-source Process Designer (basic)
// WASM plugin for GoatFlow: form-based management and validation of OTRS-compatible
// pm_process, pm_activity, pm_activity_dialog, pm_transition, and pm_transition_action
// definitions plus a read-only SVG workflow diagram renderer.
package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unsafe"
)

const pluginVersion = "1.1.0"

var validEntityIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

var validMatcherTypes = map[string]bool{
	"String":     true,
	"NotString":  true,
	"Regexp":     true,
	"In":         true,
	"Contains":   true,
	"Empty":      true,
	"NotEmpty":   true,
	"NumericEQ":  true,
	"NumericGT":  true,
	"NumericGTE": true,
	"NumericLT":  true,
	"NumericLTE": true,
}

var idSeq int64

var manifestJSON = `{
  "name": "process-designer",
  "version": "` + pluginVersion + `",
  "description": "Visual drag-and-drop process designer, workflow forms with validation, and SVG diagrams for OTRS pm_* definitions",
  "author": "GoatFlow Team",
  "license": "Apache-2.0",
  "homepage": "https://goatflow.io",
  "icon": "fa-diagram-project",
  "menu_items": [
    {
      "id": "process-designer-admin",
      "label": "Process Designer",
      "icon": "fa-diagram-project",
      "path": "/admin/process-designer",
      "location": "admin",
      "order": 45
    }
  ],
  "routes": [
    {"method": "GET", "path": "/admin/process-designer", "handler": "page_designer", "middleware": ["auth", "admin"], "description": "Admin Process Designer workbench"},
    {"method": "GET", "path": "/api/plugins/process-designer/overview", "handler": "api_overview", "middleware": ["auth", "admin"], "description": "Load processes, activities, dialogs, transitions, actions, and reference options"},
    {"method": "GET", "path": "/api/plugins/process-designer/processes", "handler": "api_list_processes", "middleware": ["auth", "admin"], "description": "List workflow processes"},
    {"method": "GET", "path": "/api/plugins/process-designer/processes/:entity_id", "handler": "api_get_process", "middleware": ["auth", "admin"], "description": "Get process definition"},
    {"method": "POST", "path": "/api/plugins/process-designer/processes", "handler": "api_save_process", "middleware": ["auth", "admin"], "description": "Create or update a workflow process"},
    {"method": "POST", "path": "/api/plugins/process-designer/processes/:entity_id/canvas", "handler": "api_save_canvas", "middleware": ["auth", "admin"], "description": "Save visual canvas layout, start activity, and transition paths"},
    {"method": "DELETE", "path": "/api/plugins/process-designer/processes/:entity_id", "handler": "api_delete_process", "middleware": ["auth", "admin"], "description": "Delete a workflow process"},
    {"method": "GET", "path": "/api/plugins/process-designer/processes/:entity_id/diagram", "handler": "api_process_diagram", "middleware": ["auth", "admin"], "description": "Compute read-only process diagram graph"},
    {"method": "POST", "path": "/api/plugins/process-designer/activities", "handler": "api_save_activity", "middleware": ["auth", "admin"], "description": "Create or update a workflow activity"},
    {"method": "DELETE", "path": "/api/plugins/process-designer/activities/:entity_id", "handler": "api_delete_activity", "middleware": ["auth", "admin"], "description": "Delete an unreferenced activity"},
    {"method": "POST", "path": "/api/plugins/process-designer/dialogs", "handler": "api_save_dialog", "middleware": ["auth", "admin"], "description": "Create or update an activity dialog"},
    {"method": "DELETE", "path": "/api/plugins/process-designer/dialogs/:entity_id", "handler": "api_delete_dialog", "middleware": ["auth", "admin"], "description": "Delete an unreferenced activity dialog"},
    {"method": "POST", "path": "/api/plugins/process-designer/transitions", "handler": "api_save_transition", "middleware": ["auth", "admin"], "description": "Create or update a workflow transition"},
    {"method": "DELETE", "path": "/api/plugins/process-designer/transitions/:entity_id", "handler": "api_delete_transition", "middleware": ["auth", "admin"], "description": "Delete an unreferenced transition"},
    {"method": "POST", "path": "/api/plugins/process-designer/transition-actions", "handler": "api_save_transition_action", "middleware": ["auth", "admin"], "description": "Create or update a transition action"},
    {"method": "DELETE", "path": "/api/plugins/process-designer/transition-actions/:entity_id", "handler": "api_delete_transition_action", "middleware": ["auth", "admin"], "description": "Delete an unreferenced transition action"}
  ],
  "resources": {
    "memory_mb": 64,
    "call_timeout": "20s",
    "permissions": [
      {
        "type": "db",
        "access": "readwrite",
        "scope": ["pm_process", "pm_activity", "pm_activity_dialog", "pm_transition", "pm_transition_action", "pm_process_preferences", "pm_entity_sync", "pm_process_template"]
      },
      {
        "type": "db",
        "access": "read",
        "scope": ["dynamic_field", "gk_custom_field_def", "sla", "queue", "ticket_priority", "ticket_state", "ticket_type", "service", "users"]
      }
    ]
  },
  "error_codes": [
    {"code": "forbidden", "message": "Access denied", "http_status": 403},
    {"code": "not_found", "message": "Process entity not found", "http_status": 404},
    {"code": "conflict", "message": "Entity is referenced by an active definition", "http_status": 409},
    {"code": "validation_error", "message": "Validation failed", "http_status": 422},
    {"code": "bad_request", "message": "Invalid request payload", "http_status": 400},
    {"code": "db_error", "message": "Database error", "http_status": 500}
  ]
}`

func main() {}

//export gk_malloc
func gk_malloc(size uint32) uint32 {
	if size == 0 {
		size = 1
	}
	buf := make([]byte, size)
	return uint32(uintptr(unsafe.Pointer(&buf[0])))
}

//export gk_free
// gk_free is intentionally a no-op. gk_malloc returns a pointer into a
// TinyGo Go-heap slice (make([]byte, size)), so there is no explicit free
// primitive to call: the GC reclaims the buffer when it becomes unreachable.
// The host has no free API of its own either (its only guest imports are
// host_call and log); it calls this export at most once per pointer it
// allocated via gk_malloc, and the guest never calls gk_free itself, so
// there is no double-free path. Keeping this as a no-op (rather than
// tracking allocations) is therefore explicit and safe.
func gk_free(ptr uint32) {}

//export gk_register
func gk_register() uint64 {
	ptr := gk_malloc(uint32(len(manifestJSON)))
	dst := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), len(manifestJSON))
	copy(dst, manifestJSON)
	return (uint64(ptr) << 32) | uint64(len(manifestJSON))
}

//export gk_call
func gk_call(fnPtr, fnLen, argsPtr, argsLen uint32) uint64 {
	fn := readString(fnPtr, fnLen)
	argsRaw := readString(argsPtr, argsLen)

	var args map[string]any
	if strings.TrimSpace(argsRaw) != "" {
		_ = json.Unmarshal([]byte(argsRaw), &args)
	}
	if args == nil {
		args = map[string]any{}
	}

	var result string
	switch fn {
	case "__health_ping__":
		result = jsonString(map[string]any{"status": "ok", "plugin": "process-designer", "version": pluginVersion})
	case "page_designer":
		result = handlePageDesigner(args)
	case "api_overview":
		result = handleOverview(args)
	case "api_list_processes":
		result = handleListProcesses(args)
	case "api_get_process":
		result = handleGetProcess(args)
	case "api_save_process":
		result = handleSaveProcess(args)
	case "api_save_canvas":
		result = handleSaveCanvas(args)
	case "api_delete_process":
		result = handleDeleteProcess(args)
	case "api_process_diagram":
		result = handleProcessDiagram(args)
	case "api_save_activity":
		result = handleSaveActivity(args)
	case "api_delete_activity":
		result = handleDeleteActivity(args)
	case "api_save_dialog":
		result = handleSaveDialog(args)
	case "api_delete_dialog":
		result = handleDeleteDialog(args)
	case "api_save_transition":
		result = handleSaveTransition(args)
	case "api_delete_transition":
		result = handleDeleteTransition(args)
	case "api_save_transition_action":
		result = handleSaveTransitionAction(args)
	case "api_delete_transition_action":
		result = handleDeleteTransitionAction(args)
	default:
		result = errJSON(404, "unknown function: "+fn)
	}

	ptr := gk_malloc(uint32(len(result)))
	dst := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), len(result))
	copy(dst, result)
	return (uint64(ptr) << 32) | uint64(len(result))
}

func readString(ptr, length uint32) string {
	if ptr == 0 || length == 0 {
		return ""
	}
	return unsafe.String((*byte)(unsafe.Pointer(uintptr(ptr))), length)
}

//go:wasmimport gk host_call
func hostCall(fnPtr, fnLen, argsPtr, argsLen uint32) uint64

func callHost(fn string, args any) ([]byte, error) {
	argsJSON, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	fnPtr := gk_malloc(uint32(len(fn)))
	copy(unsafe.Slice((*byte)(unsafe.Pointer(uintptr(fnPtr))), len(fn)), fn)

	argsPtr := gk_malloc(uint32(len(argsJSON)))
	copy(unsafe.Slice((*byte)(unsafe.Pointer(uintptr(argsPtr))), len(argsJSON)), argsJSON)

	res := hostCall(fnPtr, uint32(len(fn)), argsPtr, uint32(len(argsJSON)))
	if res == 0 {
		return nil, fmt.Errorf("host call %s failed", fn)
	}
	ptr := uint32(res >> 32)
	length := uint32(res & 0xFFFFFFFF)
	return []byte(readString(ptr, length)), nil
}

func dbQuery(query string, args ...any) ([]map[string]any, error) {
	if args == nil {
		args = []any{}
	}
	resp, err := callHost("db_query", map[string]any{"query": query, "args": args})
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	if err := json.Unmarshal(resp, &rows); err != nil {
		return nil, fmt.Errorf("decode db_query result: %w", err)
	}
	return rows, nil
}

func dbExec(query string, args ...any) (int64, error) {
	if args == nil {
		args = []any{}
	}
	resp, err := callHost("db_exec", map[string]any{"query": query, "args": args})
	if err != nil {
		return 0, err
	}
	var out struct {
		Affected int64 `json:"affected"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return 0, fmt.Errorf("decode db_exec result: %w", err)
	}
	return out.Affected, nil
}

// hostNow returns the host's current time. The host's time_now call returns
// {"now": "<RFC3339Nano>"} (see internal/platform/plugin/hostcall.go); any
// other shape, a malformed timestamp, or a host-call failure falls back to
// the guest clock.
func hostNow() time.Time {
	resp, err := callHost("time_now", map[string]any{})
	if err == nil {
		var out struct {
			Now string `json:"now"`
		}
		if json.Unmarshal(resp, &out) == nil && out.Now != "" {
			for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
				if parsed, pErr := time.Parse(layout, out.Now); pErr == nil {
					return parsed.UTC()
				}
			}
		}
	}
	return time.Now().UTC()
}

func bytesArg(s string) map[string]any {
	return map[string]any{
		"_bytes_b64": base64.StdEncoding.EncodeToString([]byte(s)),
	}
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func errJSON(status int, msg string) string {
	return jsonString(map[string]any{"error": msg, "status": status})
}

func validationErrJSON(msg string, fieldErrors map[string]string) string {
	return jsonString(map[string]any{
		"error":        msg,
		"status":       422,
		"field_errors": fieldErrors,
	})
}

func requireAdmin(args map[string]any) (int64, bool) {
	uid := asInt64(args["_user_id"])
	if uid <= 0 {
		// No authenticated user identity: refuse rather than attributing
		// the change to a fabricated uid (previously defaulted to 1).
		// All callers translate ok==false into a 403.
		return 0, false
	}
	isAdmin := asBool(args["_is_admin"])
	if !isAdmin {
		role := strings.ToLower(strings.TrimSpace(asString(args["_user_role"])))
		isAdmin = role == "admin"
	}
	return uid, isAdmin
}

func nextEntityID(prefix string) string {
	idSeq++
	ts := hostNow().UnixMilli()
	return fmt.Sprintf("%s-%s%d", prefix, strconv.FormatInt(ts, 16), idSeq)
}

func normalizeEntityID(raw, prefix string, fieldErrs map[string]string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nextEntityID(prefix)
	}
	if len(trimmed) > 50 {
		fieldErrs["entity_id"] = "Entity ID must be 50 characters or fewer"
		return trimmed
	}
	if !validEntityIDRE.MatchString(trimmed) {
		fieldErrs["entity_id"] = "Entity ID may only contain letters, digits, '.', '_' and '-'"
	}
	return trimmed
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case bool:
		if t {
			return "true"
		}
		return "false"
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

func asInt64(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return n
	default:
		return 0
	}
}

func asInt(v any) int {
	return int(asInt64(v))
}

func asBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return s == "1" || s == "true" || s == "yes" || s == "on"
	default:
		return false
	}
}

func lookupCI(m map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v, true
		}
	}
	for mk, mv := range m {
		for _, k := range keys {
			if strings.EqualFold(mk, k) {
				return mv, true
			}
		}
	}
	return nil, false
}

func asMap(v any) map[string]any {
	if v == nil {
		return map[string]any{}
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// orderedIDList reads either a sequence ([]any / []string) or OTRS position-keyed map ({"1": "ID"}).
func orderedIDList(v any) []string {
	if v == nil {
		return nil
	}
	switch t := v.(type) {
	case []string:
		out := make([]string, 0, len(t))
		for _, s := range t {
			if tr := strings.TrimSpace(s); tr != "" {
				out = append(out, tr)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if tr := strings.TrimSpace(asString(item)); tr != "" {
				out = append(out, tr)
			}
		}
		return out
	case map[string]any:
		if len(t) == 0 {
			return nil
		}
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			ni, ei := strconv.Atoi(keys[i])
			nj, ej := strconv.Atoi(keys[j])
			if ei == nil && ej == nil {
				return ni < nj
			}
			return keys[i] < keys[j]
		})
		out := make([]string, 0, len(keys))
		for _, k := range keys {
			if tr := strings.TrimSpace(asString(t[k])); tr != "" {
				out = append(out, tr)
			}
		}
		return out
	case string:
		if tr := strings.TrimSpace(t); tr != "" {
			return []string{tr}
		}
		return nil
	default:
		return nil
	}
}

// ============================================================
// Tolerant JSON/YAML Decoder & Canonical YAML Encoder
// ============================================================

type yamlLine struct {
	indent int
	text   string
}

func decodeConfigMap(raw string) map[string]any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" || trimmed == "~" {
		return map[string]any{}
	}
	if strings.HasPrefix(trimmed, "{") {
		var out map[string]any
		if json.Unmarshal([]byte(trimmed), &out) == nil && out != nil {
			return out
		}
	}
	lines := tokenizeYAMLLines(trimmed)
	if len(lines) == 0 {
		return map[string]any{}
	}
	val, _ := parseYAMLNode(lines, 0)
	if m, ok := val.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func tokenizeYAMLLines(raw string) []yamlLine {
	rawLines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	out := make([]yamlLine, 0, len(rawLines))
	for _, rl := range rawLines {
		stripped := stripYAMLComment(rl)
		trimmed := strings.TrimSpace(stripped)
		if trimmed == "" || trimmed == "---" || trimmed == "..." {
			continue
		}
		indent := 0
		for indent < len(stripped) && stripped[indent] == ' ' {
			indent++
		}
		out = append(out, yamlLine{indent: indent, text: strings.TrimSpace(stripped[indent:])})
	}
	return out
}

func stripYAMLComment(line string) string {
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble && ch == '\\' {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if ch == '#' && !inSingle && !inDouble {
			if i == 0 || line[i-1] == ' ' || line[i-1] == '\t' {
				return line[:i]
			}
		}
	}
	return line
}

func parseYAMLNode(lines []yamlLine, idx int) (any, int) {
	if idx >= len(lines) {
		return nil, idx
	}
	baseIndent := lines[idx].indent
	if strings.HasPrefix(lines[idx].text, "- ") || lines[idx].text == "-" {
		return parseYAMLSeq(lines, idx, baseIndent)
	}
	return parseYAMLMap(lines, idx, baseIndent)
}

func parseYAMLSeq(lines []yamlLine, idx int, baseIndent int) ([]any, int) {
	out := make([]any, 0)
	for idx < len(lines) {
		ln := lines[idx]
		if ln.indent < baseIndent {
			break
		}
		if ln.indent > baseIndent || !(strings.HasPrefix(ln.text, "- ") || ln.text == "-") {
			break
		}
		rest := strings.TrimSpace(strings.TrimPrefix(ln.text, "-"))
		idx++
		if rest == "" {
			if idx < len(lines) && lines[idx].indent > baseIndent {
				child, nextIdx := parseYAMLNode(lines, idx)
				out = append(out, child)
				idx = nextIdx
			} else {
				out = append(out, nil)
			}
			continue
		}
		if k, v, isKV := splitYAMLKV(rest); isKV {
			itemIndent := ln.indent + 2
			m := map[string]any{}
			if v == "" {
				if idx < len(lines) && lines[idx].indent >= itemIndent {
					child, nextIdx := parseYAMLNode(lines, idx)
					m[k] = child
					idx = nextIdx
				} else {
					m[k] = map[string]any{}
				}
			} else {
				m[k] = parseYAMLScalar(v)
			}
			if idx < len(lines) && lines[idx].indent >= itemIndent && !strings.HasPrefix(lines[idx].text, "- ") {
				more, nextIdx := parseYAMLMap(lines, idx, lines[idx].indent)
				for mk, mv := range more {
					m[mk] = mv
				}
				idx = nextIdx
			}
			out = append(out, m)
			continue
		}
		out = append(out, parseYAMLScalar(rest))
	}
	return out, idx
}

func parseYAMLMap(lines []yamlLine, idx int, baseIndent int) (map[string]any, int) {
	out := make(map[string]any)
	for idx < len(lines) {
		ln := lines[idx]
		if ln.indent < baseIndent {
			break
		}
		if ln.indent > baseIndent {
			// Unexpected deeper indent; consume subtree to avoid infinite loop.
			idx++
			continue
		}
		if strings.HasPrefix(ln.text, "- ") || ln.text == "-" {
			break
		}
		k, v, isKV := splitYAMLKV(ln.text)
		if !isKV {
			idx++
			continue
		}
		idx++
		if v == "" {
			if idx < len(lines) && lines[idx].indent > baseIndent {
				child, nextIdx := parseYAMLNode(lines, idx)
				out[k] = child
				idx = nextIdx
			} else if idx < len(lines) && lines[idx].indent == baseIndent && (strings.HasPrefix(lines[idx].text, "- ") || lines[idx].text == "-") {
				seq, nextIdx := parseYAMLSeq(lines, idx, baseIndent)
				out[k] = seq
				idx = nextIdx
			} else {
				out[k] = nil
			}
			continue
		}
		out[k] = parseYAMLScalar(v)
	}
	return out, idx
}

func splitYAMLKV(text string) (string, string, bool) {
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble && ch == '\\' {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if ch == ':' && !inSingle && !inDouble {
			if i+1 == len(text) || text[i+1] == ' ' {
				rawKey := strings.TrimSpace(text[:i])
				key := asString(parseYAMLScalar(rawKey))
				val := strings.TrimSpace(text[i+1:])
				return key, val, true
			}
		}
	}
	return "", "", false
}

func parseYAMLScalar(v string) any {
	s := strings.TrimSpace(v)
	if s == "" || s == "null" || s == "~" {
		return nil
	}
	if s == "{}" {
		return map[string]any{}
	}
	if s == "[]" {
		return []any{}
	}
	if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
		var parsed any
		if json.Unmarshal([]byte(s), &parsed) == nil {
			return parsed
		}
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		inner := s[1 : len(s)-1]
		return strings.ReplaceAll(inner, "''", "'")
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var unquoted string
		if json.Unmarshal([]byte(s), &unquoted) == nil {
			return unquoted
		}
		return s[1 : len(s)-1]
	}
	switch strings.ToLower(s) {
	case "true":
		return true
	case "false":
		return false
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f
	}
	return s
}

func encodeCanonicalYAML(v any) string {
	var b strings.Builder
	b.WriteString("---\n")
	writeYAMLValue(&b, v, 0)
	return b.String()
}

func writeYAMLValue(b *strings.Builder, v any, indent int) {
	switch t := v.(type) {
	case nil:
		b.WriteString("null\n")
	case bool:
		if t {
			b.WriteString("true\n")
		} else {
			b.WriteString("false\n")
		}
	case int:
		b.WriteString(strconv.Itoa(t))
		b.WriteByte('\n')
	case int64:
		b.WriteString(strconv.FormatInt(t, 10))
		b.WriteByte('\n')
	case float64:
		if t == float64(int64(t)) {
			b.WriteString(strconv.FormatInt(int64(t), 10))
		} else {
			b.WriteString(strconv.FormatFloat(t, 'f', -1, 64))
		}
		b.WriteByte('\n')
	case string:
		b.WriteString(formatYAMLScalar(t))
		b.WriteByte('\n')
	case []string:
		if len(t) == 0 {
			b.WriteString("[]\n")
			return
		}
		for i, item := range t {
			if i > 0 || indent > 0 {
				b.WriteString(strings.Repeat(" ", indent))
			}
			b.WriteString("- ")
			b.WriteString(formatYAMLScalar(item))
			b.WriteByte('\n')
		}
	case []any:
		if len(t) == 0 {
			b.WriteString("[]\n")
			return
		}
		for _, item := range t {
			b.WriteString(strings.Repeat(" ", indent))
			switch sub := item.(type) {
			case map[string]any, []any, []string:
				if mSub, ok := sub.(map[string]any); ok && len(mSub) == 0 {
					b.WriteString("- {}\n")
				} else {
					b.WriteString("-\n")
					writeYAMLValue(b, sub, indent+2)
				}
			default:
				b.WriteString("- ")
				writeYAMLValue(b, sub, 0)
			}
		}
	case map[string]any:
		if len(t) == 0 {
			b.WriteString("{}\n")
			return
		}
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			val := t[k]
			b.WriteString(strings.Repeat(" ", indent))
			b.WriteString(formatYAMLScalar(k))
			b.WriteByte(':')
			switch sub := val.(type) {
			case map[string]any:
				if len(sub) == 0 {
					b.WriteString(" {}\n")
				} else {
					b.WriteByte('\n')
					writeYAMLValue(b, sub, indent+2)
				}
			case []any:
				if len(sub) == 0 {
					b.WriteString(" []\n")
				} else {
					b.WriteByte('\n')
					writeYAMLValue(b, sub, indent+2)
				}
			case []string:
				if len(sub) == 0 {
					b.WriteString(" []\n")
				} else {
					b.WriteByte('\n')
					for _, item := range sub {
						b.WriteString(strings.Repeat(" ", indent+2))
						b.WriteString("- ")
						b.WriteString(formatYAMLScalar(item))
						b.WriteByte('\n')
					}
				}
			default:
				b.WriteByte(' ')
				writeYAMLValue(b, sub, 0)
			}
		}
	default:
		b.WriteString(formatYAMLScalar(asString(v)))
		b.WriteByte('\n')
	}
}

func formatYAMLScalar(s string) string {
	if s == "" {
		return `""`
	}
	if strings.ContainsAny(s, "\n\r\t\\") {
		quoted, _ := json.Marshal(s)
		return string(quoted)
	}
	low := strings.ToLower(s)
	if low == "true" || low == "false" || low == "null" || low == "~" || low == "yes" || low == "no" {
		return `'` + s + `'`
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return `'` + s + `'`
	}
	if s[0] == '\'' || s[0] == '"' || s[0] == '-' || s[0] == '?' || s[0] == ':' ||
		s[0] == '[' || s[0] == ']' || s[0] == '{' || s[0] == '}' || s[0] == '#' ||
		s[0] == '&' || s[0] == '*' || s[0] == '!' || s[0] == '|' || s[0] == '>' ||
		s[0] == '%' || s[0] == '@' || s[0] == '`' || s[0] == ' ' || s[len(s)-1] == ' ' ||
		strings.Contains(s, ": ") || strings.Contains(s, " #") {
		return `'` + strings.ReplaceAll(s, `'`, `''`) + `'`
	}
	return s
}

// ============================================================
// Domain Loaders & Reference Helpers
// ============================================================

func stateLabel(stateID string) string {
	switch strings.TrimSpace(stateID) {
	case "S1":
		return "Active"
	case "S2":
		return "Inactive"
	case "S3":
		return "FadeAway"
	default:
		if stateID == "" {
			return "Unknown"
		}
		return stateID
	}
}

func upsertEntitySync(entityType, entityID, nowStr string) error {
	rows, err := dbQuery(`SELECT entity_id FROM pm_entity_sync WHERE entity_type = ? AND entity_id = ?`, entityType, entityID)
	if err != nil {
		return err
	}
	if len(rows) > 0 {
		_, err = dbExec(`UPDATE pm_entity_sync SET sync_state = 'active', change_time = ? WHERE entity_type = ? AND entity_id = ?`,
			nowStr, entityType, entityID)
		return err
	}
	_, err = dbExec(`INSERT INTO pm_entity_sync (entity_type, entity_id, sync_state, create_time, change_time) VALUES (?, ?, 'active', ?, ?)`,
		entityType, entityID, nowStr, nowStr)
	return err
}

func entityExists(table, entityID string) (bool, error) {
	var q string
	switch table {
	case "pm_activity":
		q = `SELECT entity_id FROM pm_activity WHERE entity_id = ?`
	case "pm_activity_dialog":
		q = `SELECT entity_id FROM pm_activity_dialog WHERE entity_id = ?`
	case "pm_transition":
		q = `SELECT entity_id FROM pm_transition WHERE entity_id = ?`
	case "pm_transition_action":
		q = `SELECT entity_id FROM pm_transition_action WHERE entity_id = ?`
	case "pm_process":
		q = `SELECT entity_id FROM pm_process WHERE entity_id = ?`
	default:
		return false, fmt.Errorf("unsupported lookup table %s", table)
	}
	rows, err := dbQuery(q, entityID)
	if err != nil {
		return false, err
	}
	return len(rows) > 0, nil
}

type pathEdgeItem struct {
	FromActivity       string   `json:"from_activity"`
	TransitionEntityID string   `json:"transition_entity_id"`
	ToActivity         string   `json:"to_activity"`
	TransitionActions  []string `json:"transition_actions"`
}

func loadProcessSummaries() ([]map[string]any, error) {
	rows, err := dbQuery(`SELECT id, entity_id, name, state_entity_id, layout, config, change_time FROM pm_process ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		entityID := asString(r["entity_id"])
		cfg := decodeConfigMap(asString(r["config"]))
		layout := decodeConfigMap(asString(r["layout"]))
		startAct := strings.TrimSpace(asString(cfg["StartActivity"]))
		startDlg := strings.TrimSpace(asString(cfg["StartActivityDialog"]))
		desc := asString(cfg["Description"])

		actSet := map[string]bool{}
		if startAct != "" {
			actSet[startAct] = true
		}
		pathRaw := asMap(cfg["Path"])
		paths := extractPathItems(pathRaw)
		for _, p := range paths {
			if p.FromActivity != "" {
				actSet[p.FromActivity] = true
			}
			if p.ToActivity != "" {
				actSet[p.ToActivity] = true
			}
		}

		out = append(out, map[string]any{
			"id":                    asInt(r["id"]),
			"entity_id":             entityID,
			"name":                  asString(r["name"]),
			"state_entity_id":       asString(r["state_entity_id"]),
			"state_label":           stateLabel(asString(r["state_entity_id"])),
			"description":           desc,
			"start_activity":        startAct,
			"start_activity_dialog": startDlg,
			"activity_count":        len(actSet),
			"transition_count":      len(paths),
			"paths":                 paths,
			"layout":                layout,
			"change_time":           asString(r["change_time"]),
		})
	}
	return out, nil
}

func extractPathItems(pathRaw map[string]any) []pathEdgeItem {
	fromKeys := make([]string, 0, len(pathRaw))
	for k := range pathRaw {
		fromKeys = append(fromKeys, k)
	}
	sort.Strings(fromKeys)

	var paths []pathEdgeItem
	for _, fromAct := range fromKeys {
		stepMap := asMap(pathRaw[fromAct])
		trKeys := make([]string, 0, len(stepMap))
		for k := range stepMap {
			trKeys = append(trKeys, k)
		}
		sort.Strings(trKeys)
		for _, trID := range trKeys {
			step := asMap(stepMap[trID])
			toAct := strings.TrimSpace(asString(step["ActivityEntityID"]))
			actions := orderedIDList(step["TransitionAction"])
			if actions == nil {
				actions = []string{}
			}
			paths = append(paths, pathEdgeItem{
				FromActivity:       fromAct,
				TransitionEntityID: trID,
				ToActivity:         toAct,
				TransitionActions:  actions,
			})
		}
	}
	if paths == nil {
		return []pathEdgeItem{}
	}
	return paths
}

func loadActivities() ([]map[string]any, error) {
	rows, err := dbQuery(`SELECT id, entity_id, name, config, change_time FROM pm_activity ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		cfg := decodeConfigMap(asString(r["config"]))
		dlgs := orderedIDList(cfg["ActivityDialog"])
		if dlgs == nil {
			dlgs = []string{}
		}
		slaRaw := asMap(cfg["SLA"])
		sla := map[string]any{
			"deadline_minutes": asInt(slaRaw["DeadlineMinutes"]),
			"notify_percent":   asInt(slaRaw["NotifyPercent"]),
			"calendar":         asString(slaRaw["Calendar"]),
			"sla_id":           asInt(slaRaw["SLAID"]),
		}
		out = append(out, map[string]any{
			"id":               asInt(r["id"]),
			"entity_id":        asString(r["entity_id"]),
			"name":             asString(r["name"]),
			"activity_dialogs": dlgs,
			"sla":              sla,
			"change_time":      asString(r["change_time"]),
		})
	}
	return out, nil
}

func loadDialogs() ([]map[string]any, error) {
	rows, err := dbQuery(`SELECT id, entity_id, name, config, change_time FROM pm_activity_dialog ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		cfg := decodeConfigMap(asString(r["config"]))
		ifaces := orderedIDList(cfg["Interface"])
		if ifaces == nil {
			ifaces = []string{}
		}
		fieldOrder := orderedIDList(cfg["FieldOrder"])
		fieldsMap := asMap(cfg["Fields"])
		if len(fieldOrder) == 0 && len(fieldsMap) > 0 {
			for k := range fieldsMap {
				fieldOrder = append(fieldOrder, k)
			}
			sort.Strings(fieldOrder)
		}
		fields := make([]map[string]any, 0, len(fieldOrder))
		seen := map[string]bool{}
		for _, k := range fieldOrder {
			if seen[k] {
				continue
			}
			seen[k] = true
			fc := asMap(fieldsMap[k])
			disp := 1
			if v, ok := fc["Display"]; ok && v != nil {
				disp = asInt(v)
			}
			fields = append(fields, map[string]any{
				"key":           k,
				"display":       disp,
				"default_value": asString(fc["DefaultValue"]),
				"description":   asString(fc["DescriptionShort"]),
			})
		}
		out = append(out, map[string]any{
			"id":                 asInt(r["id"]),
			"entity_id":          asString(r["entity_id"]),
			"name":               asString(r["name"]),
			"description_short":  asString(cfg["DescriptionShort"]),
			"description_long":   asString(cfg["DescriptionLong"]),
			"interface":          ifaces,
			"permission":         asString(cfg["Permission"]),
			"required_lock":      asInt(cfg["RequiredLock"]),
			"submit_advice_text": asString(cfg["SubmitAdviceText"]),
			"submit_button_text": asString(cfg["SubmitButtonText"]),
			"fields":             fields,
			"change_time":        asString(r["change_time"]),
		})
	}
	return out, nil
}

func loadTransitions() ([]map[string]any, error) {
	rows, err := dbQuery(`SELECT id, entity_id, name, config, change_time FROM pm_transition ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		cfg := decodeConfigMap(asString(r["config"]))
		condLinking := strings.ToLower(strings.TrimSpace(asString(cfg["ConditionLinking"])))
		if condLinking == "" {
			condLinking = "and"
		}
		condMap := asMap(cfg["Condition"])
		groupKeys := make([]string, 0, len(condMap))
		for k := range condMap {
			groupKeys = append(groupKeys, k)
		}
		sort.Slice(groupKeys, func(i, j int) bool {
			ni, ei := strconv.Atoi(groupKeys[i])
			nj, ej := strconv.Atoi(groupKeys[j])
			if ei == nil && ej == nil {
				return ni < nj
			}
			return groupKeys[i] < groupKeys[j]
		})
		groups := make([]map[string]any, 0, len(groupKeys))
		for _, gk := range groupKeys {
			gRaw := asMap(condMap[gk])
			gType := strings.ToLower(strings.TrimSpace(asString(gRaw["Type"])))
			if gType == "" {
				gType = "and"
			}
			fieldsRaw := asMap(gRaw["Fields"])
			fKeys := make([]string, 0, len(fieldsRaw))
			for fk := range fieldsRaw {
				fKeys = append(fKeys, fk)
			}
			sort.Strings(fKeys)
			matchers := make([]map[string]any, 0, len(fKeys))
			for _, fk := range fKeys {
				fm := asMap(fieldsRaw[fk])
				matchers = append(matchers, map[string]any{
					"field": fk,
					"type":  asString(fm["Type"]),
					"match": asString(fm["Match"]),
				})
			}
			groups = append(groups, map[string]any{
				"type":     gType,
				"matchers": matchers,
			})
		}
		out = append(out, map[string]any{
			"id":                asInt(r["id"]),
			"entity_id":         asString(r["entity_id"]),
			"name":              asString(r["name"]),
			"condition_linking": condLinking,
			"conditions":        groups,
			"has_conditions":    len(groups) > 0,
			"change_time":       asString(r["change_time"]),
		})
	}
	return out, nil
}

func loadTransitionActions() ([]map[string]any, error) {
	rows, err := dbQuery(`SELECT id, entity_id, name, config, change_time FROM pm_transition_action ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		cfg := decodeConfigMap(asString(r["config"]))
		mod := asString(cfg["Module"])
		actionCfg := asMap(cfg["Config"])
		cfgKeys := make([]string, 0, len(actionCfg))
		for k := range actionCfg {
			cfgKeys = append(cfgKeys, k)
		}
		sort.Strings(cfgKeys)
		pairs := make([]map[string]string, 0, len(cfgKeys))
		for _, k := range cfgKeys {
			pairs = append(pairs, map[string]string{
				"key":   k,
				"value": asString(actionCfg[k]),
			})
		}
		out = append(out, map[string]any{
			"id":          asInt(r["id"]),
			"entity_id":   asString(r["entity_id"]),
			"name":        asString(r["name"]),
			"module":      mod,
			"config":      actionCfg,
			"params":      pairs,
			"change_time": asString(r["change_time"]),
		})
	}
	return out, nil
}

func loadReferenceOptions() map[string]any {
	dfNames := []string{}
	if rows, err := dbQuery(`SELECT name FROM dynamic_field WHERE valid_id = 1 AND internal_field = 0 ORDER BY name`); err == nil {
		for _, r := range rows {
			if n := asString(r["name"]); n != "" {
				dfNames = append(dfNames, n)
			}
		}
	}
	cfNames := []string{}
	if rows, err := dbQuery(`SELECT name FROM gk_custom_field_def ORDER BY name`); err == nil {
		for _, r := range rows {
			if n := asString(r["name"]); n != "" {
				cfNames = append(cfNames, n)
			}
		}
	}
	slas := []map[string]any{}
	if rows, err := dbQuery(`SELECT id, name FROM sla WHERE valid_id = 1 ORDER BY name, id`); err == nil {
		for _, r := range rows {
			slas = append(slas, map[string]any{"id": asInt(r["id"]), "name": asString(r["name"])})
		}
	}
	return map[string]any{
		"dynamic_fields": dfNames,
		"custom_fields":  cfNames,
		"slas":           slas,
		"matcher_types": []string{
			"String", "NotString", "Regexp", "In", "Contains",
			"Empty", "NotEmpty", "NumericEQ", "NumericGT", "NumericGTE", "NumericLT", "NumericLTE",
		},
		"action_modules": []string{
			"TicketStateSet", "TicketQueueSet", "TicketOwnerSet", "TicketResponsibleSet",
			"TicketPrioritySet", "TicketTypeSet", "TicketTitleSet", "TicketServiceSet",
			"TicketSLASet", "DynamicFieldSet", "CustomFieldSet", "TicketArticleCreate",
		},
		"dialog_fields_standard": []string{
			"Title", "QueueID", "Queue", "StateID", "State", "PriorityID", "Priority",
			"TypeID", "Type", "OwnerID", "Owner", "ResponsibleID", "ServiceID", "SLAID",
			"CustomerID", "CustomerUserID", "Article",
		},
	}
}

// ============================================================
// API Handlers
// ============================================================

func handleOverview(args map[string]any) string {
	if _, ok := requireAdmin(args); !ok {
		return errJSON(403, "Admin access required")
	}
	procs, err := loadProcessSummaries()
	if err != nil {
		return errJSON(500, "Failed to load processes: "+err.Error())
	}
	acts, err := loadActivities()
	if err != nil {
		return errJSON(500, "Failed to load activities: "+err.Error())
	}
	dlgs, err := loadDialogs()
	if err != nil {
		return errJSON(500, "Failed to load dialogs: "+err.Error())
	}
	trs, err := loadTransitions()
	if err != nil {
		return errJSON(500, "Failed to load transitions: "+err.Error())
	}
	actions, err := loadTransitionActions()
	if err != nil {
		return errJSON(500, "Failed to load transition actions: "+err.Error())
	}
	return jsonString(map[string]any{
		"success":            true,
		"processes":          procs,
		"activities":         acts,
		"dialogs":            dlgs,
		"transitions":        trs,
		"transition_actions": actions,
		"options":            loadReferenceOptions(),
	})
}

func handleListProcesses(args map[string]any) string {
	if _, ok := requireAdmin(args); !ok {
		return errJSON(403, "Admin access required")
	}
	procs, err := loadProcessSummaries()
	if err != nil {
		return errJSON(500, "Failed to list processes: "+err.Error())
	}
	return jsonString(map[string]any{"success": true, "processes": procs})
}

func handleGetProcess(args map[string]any) string {
	if _, ok := requireAdmin(args); !ok {
		return errJSON(403, "Admin access required")
	}
	entityID := strings.TrimSpace(asString(args["entity_id"]))
	if entityID == "" {
		return errJSON(400, "entity_id is required")
	}
	procs, err := loadProcessSummaries()
	if err != nil {
		return errJSON(500, "Failed to load process: "+err.Error())
	}
	for _, p := range procs {
		if asString(p["entity_id"]) == entityID {
			return jsonString(map[string]any{"success": true, "process": p})
		}
	}
	return errJSON(404, "Process not found")
}

func parseCoordInt(v any) (int, bool) {
	if v == nil {
		return 0, false
	}
	switch t := v.(type) {
	case float64:
		if t >= 0 {
			return int(t + 0.5), true
		}
		return int(t - 0.5), true
	case int:
		return t, true
	case int64:
		return int(t), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		if err != nil {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
}

func validateAndBuildPaths(rawPaths []any, fieldErrs map[string]string) (map[string]any, map[string]bool, string) {
	pathMap := map[string]any{}
	seenEdges := map[string]bool{}
	involvedActs := map[string]bool{}

	for i, rp := range rawPaths {
		pm := asMap(rp)
		fromAct := strings.TrimSpace(asString(pm["from_activity"]))
		trID := strings.TrimSpace(asString(pm["transition_entity_id"]))
		toAct := strings.TrimSpace(asString(pm["to_activity"]))
		actions := orderedIDList(pm["transition_actions"])

		prefix := fmt.Sprintf("paths[%d]", i)
		if fromAct == "" {
			fieldErrs[prefix+".from_activity"] = "Source activity is required"
		} else if exists, qErr := entityExists("pm_activity", fromAct); qErr != nil {
			return nil, nil, qErr.Error()
		} else if !exists {
			fieldErrs[prefix+".from_activity"] = fmt.Sprintf("Activity %q does not exist", fromAct)
		}
		if trID == "" {
			fieldErrs[prefix+".transition_entity_id"] = "Transition is required"
		} else if exists, qErr := entityExists("pm_transition", trID); qErr != nil {
			return nil, nil, qErr.Error()
		} else if !exists {
			fieldErrs[prefix+".transition_entity_id"] = fmt.Sprintf("Transition %q does not exist", trID)
		}
		if toAct == "" {
			fieldErrs[prefix+".to_activity"] = "Target activity is required"
		} else if exists, qErr := entityExists("pm_activity", toAct); qErr != nil {
			return nil, nil, qErr.Error()
		} else if !exists {
			fieldErrs[prefix+".to_activity"] = fmt.Sprintf("Activity %q does not exist", toAct)
		}
		for _, aid := range actions {
			if exists, qErr := entityExists("pm_transition_action", aid); qErr != nil {
				return nil, nil, qErr.Error()
			} else if !exists {
				fieldErrs[prefix+".transition_actions"] = fmt.Sprintf("Transition action %q does not exist", aid)
				break
			}
		}
		edgeKey := fromAct + "->" + trID
		if fromAct != "" && trID != "" {
			if seenEdges[edgeKey] {
				fieldErrs[prefix+".transition_entity_id"] = fmt.Sprintf("Duplicate transition %q on activity %q", trID, fromAct)
			}
			seenEdges[edgeKey] = true
		}

		if len(fieldErrs) == 0 {
			involvedActs[fromAct] = true
			involvedActs[toAct] = true
			stepMap := asMap(pathMap[fromAct])
			step := map[string]any{"ActivityEntityID": toAct}
			if len(actions) > 0 {
				step["TransitionAction"] = actions
			}
			stepMap[trID] = step
			pathMap[fromAct] = stepMap
		}
	}
	return pathMap, involvedActs, ""
}

func parseAndValidateLayout(rawLayout any, fieldErrs map[string]string) (map[string]any, bool, string) {
	if rawLayout == nil {
		return nil, false, ""
	}
	inMap, ok := rawLayout.(map[string]any)
	if !ok {
		fieldErrs["layout"] = "Layout must be an object keyed by activity entity ID"
		return nil, true, ""
	}
	keys := make([]string, 0, len(inMap))
	for k := range inMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make(map[string]any, len(keys))
	for _, rawKey := range keys {
		aid := strings.TrimSpace(rawKey)
		if aid == "" {
			fieldErrs["layout"] = "Layout activity entity ID cannot be empty"
			continue
		}
		exists, qErr := entityExists("pm_activity", aid)
		if qErr != nil {
			return nil, true, qErr.Error()
		}
		if !exists {
			fieldErrs["layout."+aid] = fmt.Sprintf("Layout activity %q does not exist", aid)
			continue
		}
		pos := asMap(inMap[rawKey])
		rawX, okX := lookupCI(pos, "Left", "x")
		rawY, okY := lookupCI(pos, "Top", "y")
		lx, parsedX := parseCoordInt(rawX)
		ly, parsedY := parseCoordInt(rawY)
		if !okX || !parsedX || !okY || !parsedY {
			fieldErrs["layout."+aid] = fmt.Sprintf("Layout coordinates for %q must include numeric Left and Top values", aid)
			continue
		}
		if lx < 0 || lx > 20000 || ly < 0 || ly > 20000 {
			fieldErrs["layout."+aid] = fmt.Sprintf("Layout coordinates for %q must be between 0 and 20000", aid)
			continue
		}
		out[aid] = map[string]any{
			"Left": lx,
			"Top":  ly,
		}
	}
	return out, true, ""
}

func seedMissingLayout(layoutMap map[string]any, involvedActs map[string]bool) {
	orderedActs := make([]string, 0, len(involvedActs))
	for aid := range involvedActs {
		orderedActs = append(orderedActs, aid)
	}
	sort.Strings(orderedActs)
	for i, aid := range orderedActs {
		if _, has := layoutMap[aid]; !has {
			layoutMap[aid] = map[string]any{
				"Left": 120 + i*260,
				"Top":  140,
			}
		}
	}
}

func handleSaveProcess(args map[string]any) string {
	uid, ok := requireAdmin(args)
	if !ok {
		return errJSON(403, "Admin access required")
	}

	fieldErrs := map[string]string{}
	entityID := normalizeEntityID(asString(args["entity_id"]), "Process", fieldErrs)
	name := strings.TrimSpace(asString(args["name"]))
	if name == "" {
		fieldErrs["name"] = "Process name is required"
	} else if len(name) > 200 {
		fieldErrs["name"] = "Process name must be 200 characters or fewer"
	}

	stateID := strings.TrimSpace(asString(args["state_entity_id"]))
	if stateID == "" {
		stateID = "S1"
	}
	if stateID != "S1" && stateID != "S2" && stateID != "S3" {
		fieldErrs["state_entity_id"] = "State must be S1 (Active), S2 (Inactive), or S3 (FadeAway)"
	}

	startAct := strings.TrimSpace(asString(args["start_activity"]))
	if startAct == "" {
		fieldErrs["start_activity"] = "Start Activity is required"
	} else {
		exists, qErr := entityExists("pm_activity", startAct)
		if qErr != nil {
			return errJSON(500, "Failed to validate start activity: "+qErr.Error())
		}
		if !exists {
			fieldErrs["start_activity"] = fmt.Sprintf("Start Activity %q does not exist", startAct)
		}
	}

	startDlg := strings.TrimSpace(asString(args["start_activity_dialog"]))
	if startDlg != "" {
		exists, qErr := entityExists("pm_activity_dialog", startDlg)
		if qErr != nil {
			return errJSON(500, "Failed to validate start dialog: "+qErr.Error())
		}
		if !exists {
			fieldErrs["start_activity_dialog"] = fmt.Sprintf("Start Activity Dialog %q does not exist", startDlg)
		}
	}

	rawPaths, _ := args["paths"].([]any)
	pathMap, involvedActs, pErr := validateAndBuildPaths(rawPaths, fieldErrs)
	if pErr != "" {
		return errJSON(500, pErr)
	}
	if startAct != "" {
		involvedActs[startAct] = true
	}

	providedLayout, hasProvidedLayout, lErr := parseAndValidateLayout(args["layout"], fieldErrs)
	if lErr != "" {
		return errJSON(500, "Failed to validate layout: "+lErr)
	}

	if len(fieldErrs) > 0 {
		return validationErrJSON("Process validation failed", fieldErrs)
	}

	cfg := map[string]any{
		"Description":   strings.TrimSpace(asString(args["description"])),
		"StartActivity": startAct,
		"Path":          pathMap,
	}
	if startDlg != "" {
		cfg["StartActivityDialog"] = startDlg
	}

	// Preserve existing layout coordinates when present, then merge any supplied layout.
	rows, err := dbQuery(`SELECT id, layout FROM pm_process WHERE entity_id = ?`, entityID)
	if err != nil {
		return errJSON(500, "Failed to check existing process: "+err.Error())
	}
	layoutMap := map[string]any{}
	if len(rows) > 0 {
		layoutMap = decodeConfigMap(asString(rows[0]["layout"]))
	}
	if hasProvidedLayout {
		for k, v := range providedLayout {
			layoutMap[k] = v
		}
	}
	seedMissingLayout(layoutMap, involvedActs)

	cfgBytes := bytesArg(encodeCanonicalYAML(cfg))
	layoutBytes := bytesArg(encodeCanonicalYAML(layoutMap))
	nowStr := hostNow().UTC().Format("2006-01-02 15:04:05")

	if len(rows) > 0 {
		procDBID := asInt64(rows[0]["id"])
		_, err = dbExec(
			`UPDATE pm_process SET name = ?, state_entity_id = ?, layout = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?`,
			name, stateID, layoutBytes, cfgBytes, nowStr, uid, procDBID,
		)
	} else {
		_, err = dbExec(
			`INSERT INTO pm_process (entity_id, name, state_entity_id, layout, config, create_time, create_by, change_time, change_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			entityID, name, stateID, layoutBytes, cfgBytes, nowStr, uid, nowStr, uid,
		)
	}
	if err != nil {
		return errJSON(500, "Failed to save process: "+err.Error())
	}
	if sErr := upsertEntitySync("Process", entityID, nowStr); sErr != nil {
		return errJSON(500, "Failed to update entity sync: "+sErr.Error())
	}
	return jsonString(map[string]any{"success": true, "entity_id": entityID})
}

func handleSaveCanvas(args map[string]any) string {
	uid, ok := requireAdmin(args)
	if !ok {
		return errJSON(403, "Admin access required")
	}

	entityID := strings.TrimSpace(asString(args["entity_id"]))
	if entityID == "" {
		return errJSON(400, "entity_id is required")
	}

	rows, err := dbQuery(`SELECT id, layout, config FROM pm_process WHERE entity_id = ?`, entityID)
	if err != nil {
		return errJSON(500, "Failed to load process: "+err.Error())
	}
	if len(rows) == 0 {
		return errJSON(404, "Process not found")
	}

	existingCfg := decodeConfigMap(asString(rows[0]["config"]))
	existingLayout := decodeConfigMap(asString(rows[0]["layout"]))
	fieldErrs := map[string]string{}

	startAct := strings.TrimSpace(asString(existingCfg["StartActivity"]))
	if _, hasStart := args["start_activity"]; hasStart {
		startAct = strings.TrimSpace(asString(args["start_activity"]))
	}
	if startAct == "" {
		fieldErrs["start_activity"] = "Start Activity is required"
	} else {
		exists, qErr := entityExists("pm_activity", startAct)
		if qErr != nil {
			return errJSON(500, "Failed to validate start activity: "+qErr.Error())
		}
		if !exists {
			fieldErrs["start_activity"] = fmt.Sprintf("Start Activity %q does not exist", startAct)
		}
	}

	startDlg := strings.TrimSpace(asString(existingCfg["StartActivityDialog"]))
	if _, hasDlg := args["start_activity_dialog"]; hasDlg {
		startDlg = strings.TrimSpace(asString(args["start_activity_dialog"]))
	}
	if startDlg != "" {
		exists, qErr := entityExists("pm_activity_dialog", startDlg)
		if qErr != nil {
			return errJSON(500, "Failed to validate start dialog: "+qErr.Error())
		}
		if !exists {
			fieldErrs["start_activity_dialog"] = fmt.Sprintf("Start Activity Dialog %q does not exist", startDlg)
		}
	}

	desc := strings.TrimSpace(asString(existingCfg["Description"]))
	if _, hasDesc := args["description"]; hasDesc {
		desc = strings.TrimSpace(asString(args["description"]))
	}

	var pathMap map[string]any
	involvedActs := map[string]bool{}
	if _, hasPaths := args["paths"]; hasPaths {
		rawPaths, okPaths := args["paths"].([]any)
		if !okPaths && args["paths"] != nil {
			fieldErrs["paths"] = "paths must be an array"
		} else {
			var pErr string
			pathMap, involvedActs, pErr = validateAndBuildPaths(rawPaths, fieldErrs)
			if pErr != "" {
				return errJSON(500, pErr)
			}
		}
	} else {
		pathMap = asMap(existingCfg["Path"])
		for _, p := range extractPathItems(pathMap) {
			if p.FromActivity != "" {
				involvedActs[p.FromActivity] = true
			}
			if p.ToActivity != "" {
				involvedActs[p.ToActivity] = true
			}
		}
	}
	if startAct != "" {
		involvedActs[startAct] = true
	}

	parsedLayout, hasLayout, lErr := parseAndValidateLayout(args["layout"], fieldErrs)
	if lErr != "" {
		return errJSON(500, "Failed to validate layout: "+lErr)
	}

	if len(fieldErrs) > 0 {
		return validationErrJSON("Canvas validation failed", fieldErrs)
	}

	layoutMap := existingLayout
	if hasLayout {
		layoutMap = parsedLayout
	}
	seedMissingLayout(layoutMap, involvedActs)

	cfg := map[string]any{
		"Description":   desc,
		"StartActivity": startAct,
		"Path":          pathMap,
	}
	if startDlg != "" {
		cfg["StartActivityDialog"] = startDlg
	}

	cfgBytes := bytesArg(encodeCanonicalYAML(cfg))
	layoutBytes := bytesArg(encodeCanonicalYAML(layoutMap))
	nowStr := hostNow().UTC().Format("2006-01-02 15:04:05")
	procDBID := asInt64(rows[0]["id"])
	if _, err := dbExec(
		`UPDATE pm_process SET layout = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?`,
		layoutBytes, cfgBytes, nowStr, uid, procDBID,
	); err != nil {
		return errJSON(500, "Failed to save canvas: "+err.Error())
	}
	if sErr := upsertEntitySync("Process", entityID, nowStr); sErr != nil {
		return errJSON(500, "Failed to update entity sync: "+sErr.Error())
	}
	return handleProcessDiagram(map[string]any{
		"entity_id": entityID,
		"_user_id":  uid,
		"_is_admin": true,
	})
}

func handleDeleteProcess(args map[string]any) string {
	if _, ok := requireAdmin(args); !ok {
		return errJSON(403, "Admin access required")
	}
	entityID := strings.TrimSpace(asString(args["entity_id"]))
	if entityID == "" {
		return errJSON(400, "entity_id is required")
	}
	exists, err := entityExists("pm_process", entityID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if !exists {
		return errJSON(404, "Process not found")
	}
	if _, err := dbExec(`DELETE FROM pm_process_template WHERE process_entity_id = ?`, entityID); err != nil {
		return errJSON(500, err.Error())
	}
	if _, err := dbExec(`DELETE FROM pm_process_preferences WHERE process_entity_id = ?`, entityID); err != nil {
		return errJSON(500, err.Error())
	}
	if _, err := dbExec(`DELETE FROM pm_entity_sync WHERE entity_type = 'Process' AND entity_id = ?`, entityID); err != nil {
		return errJSON(500, err.Error())
	}
	if _, err := dbExec(`DELETE FROM pm_process WHERE entity_id = ?`, entityID); err != nil {
		return errJSON(500, err.Error())
	}
	return jsonString(map[string]any{"success": true})
}

func handleSaveActivity(args map[string]any) string {
	uid, ok := requireAdmin(args)
	if !ok {
		return errJSON(403, "Admin access required")
	}
	fieldErrs := map[string]string{}
	entityID := normalizeEntityID(asString(args["entity_id"]), "Activity", fieldErrs)
	name := strings.TrimSpace(asString(args["name"]))
	if name == "" {
		fieldErrs["name"] = "Activity name is required"
	} else if len(name) > 200 {
		fieldErrs["name"] = "Activity name must be 200 characters or fewer"
	}

	dialogs := orderedIDList(args["activity_dialogs"])
	for _, did := range dialogs {
		exists, err := entityExists("pm_activity_dialog", did)
		if err != nil {
			return errJSON(500, err.Error())
		}
		if !exists {
			fieldErrs["activity_dialogs"] = fmt.Sprintf("Activity Dialog %q does not exist", did)
			break
		}
	}

	slaMap := asMap(args["sla"])
	deadlineMins := asInt(slaMap["deadline_minutes"])
	notifyPct := asInt(slaMap["notify_percent"])
	slaID := asInt(slaMap["sla_id"])
	calName := strings.TrimSpace(asString(slaMap["calendar"]))
	if deadlineMins < 0 {
		fieldErrs["sla.deadline_minutes"] = "Deadline minutes must be >= 0"
	}
	if notifyPct < 0 || notifyPct >= 100 {
		fieldErrs["sla.notify_percent"] = "Notify percent must be between 0 and 99"
	}
	if slaID < 0 {
		fieldErrs["sla.sla_id"] = "SLA ID must be >= 0"
	}

	if len(fieldErrs) > 0 {
		return validationErrJSON("Activity validation failed", fieldErrs)
	}

	cfg := map[string]any{}
	if len(dialogs) > 0 {
		cfg["ActivityDialog"] = dialogs
	}
	if deadlineMins > 0 || notifyPct > 0 || slaID > 0 || calName != "" {
		slaCfg := map[string]any{}
		if deadlineMins > 0 {
			slaCfg["DeadlineMinutes"] = deadlineMins
		}
		if notifyPct > 0 {
			slaCfg["NotifyPercent"] = notifyPct
		}
		if calName != "" {
			slaCfg["Calendar"] = calName
		}
		if slaID > 0 {
			slaCfg["SLAID"] = slaID
		}
		cfg["SLA"] = slaCfg
	}

	cfgBytes := bytesArg(encodeCanonicalYAML(cfg))
	nowStr := hostNow().UTC().Format("2006-01-02 15:04:05")
	rows, err := dbQuery(`SELECT id FROM pm_activity WHERE entity_id = ?`, entityID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if len(rows) > 0 {
		_, err = dbExec(`UPDATE pm_activity SET name = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?`,
			name, cfgBytes, nowStr, uid, asInt64(rows[0]["id"]))
	} else {
		_, err = dbExec(`INSERT INTO pm_activity (entity_id, name, config, create_time, create_by, change_time, change_by) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			entityID, name, cfgBytes, nowStr, uid, nowStr, uid)
	}
	if err != nil {
		return errJSON(500, "Failed to save activity: "+err.Error())
	}
	if err := upsertEntitySync("Activity", entityID, nowStr); err != nil {
		return errJSON(500, err.Error())
	}
	return jsonString(map[string]any{"success": true, "entity_id": entityID})
}

func handleDeleteActivity(args map[string]any) string {
	if _, ok := requireAdmin(args); !ok {
		return errJSON(403, "Admin access required")
	}
	entityID := strings.TrimSpace(asString(args["entity_id"]))
	if entityID == "" {
		return errJSON(400, "entity_id is required")
	}
	exists, err := entityExists("pm_activity", entityID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if !exists {
		return errJSON(404, "Activity not found")
	}
	procs, err := loadProcessSummaries()
	if err != nil {
		return errJSON(500, err.Error())
	}
	for _, p := range procs {
		if asString(p["start_activity"]) == entityID {
			return errJSON(409, fmt.Sprintf("Activity %q is StartActivity of process %q", entityID, asString(p["name"])))
		}
		if paths, ok := p["paths"].([]pathEdgeItem); ok {
			for _, edge := range paths {
				if edge.FromActivity == entityID || edge.ToActivity == entityID {
					return errJSON(409, fmt.Sprintf("Activity %q is referenced by process %q", entityID, asString(p["name"])))
				}
			}
		}
	}
	_, _ = dbExec(`DELETE FROM pm_entity_sync WHERE entity_type = 'Activity' AND entity_id = ?`, entityID)
	if _, err := dbExec(`DELETE FROM pm_activity WHERE entity_id = ?`, entityID); err != nil {
		return errJSON(500, err.Error())
	}
	return jsonString(map[string]any{"success": true})
}

func handleSaveDialog(args map[string]any) string {
	uid, ok := requireAdmin(args)
	if !ok {
		return errJSON(403, "Admin access required")
	}
	fieldErrs := map[string]string{}
	entityID := normalizeEntityID(asString(args["entity_id"]), "ActivityDialog", fieldErrs)
	name := strings.TrimSpace(asString(args["name"]))
	if name == "" {
		fieldErrs["name"] = "Dialog name is required"
	} else if len(name) > 200 {
		fieldErrs["name"] = "Dialog name must be 200 characters or fewer"
	}

	ifaces := orderedIDList(args["interface"])
	if len(ifaces) == 0 {
		fieldErrs["interface"] = "Select at least one interface (AgentInterface or CustomerInterface)"
	} else {
		for _, iface := range ifaces {
			if iface != "AgentInterface" && iface != "CustomerInterface" {
				fieldErrs["interface"] = fmt.Sprintf("Unsupported interface %q", iface)
				break
			}
		}
	}

	rawFields, _ := args["fields"].([]any)
	fieldOrder := make([]string, 0, len(rawFields))
	fieldsCfg := map[string]any{}
	seenKeys := map[string]bool{}
	for i, rf := range rawFields {
		fm := asMap(rf)
		key := strings.TrimSpace(asString(fm["key"]))
		if key == "" {
			fieldErrs[fmt.Sprintf("fields[%d].key", i)] = "Field key is required"
			continue
		}
		if seenKeys[key] {
			fieldErrs[fmt.Sprintf("fields[%d].key", i)] = fmt.Sprintf("Duplicate field key %q", key)
			continue
		}
		seenKeys[key] = true
		disp := 1
		if v, exists := fm["display"]; exists && v != nil {
			disp = asInt(v)
		}
		if disp < 0 || disp > 2 {
			fieldErrs[fmt.Sprintf("fields[%d].display", i)] = "Display must be 0 (Hidden), 1 (Optional), or 2 (Required)"
		}
		entry := map[string]any{"Display": disp}
		if dv := strings.TrimSpace(asString(fm["default_value"])); dv != "" {
			entry["DefaultValue"] = dv
		}
		if d := strings.TrimSpace(asString(fm["description"])); d != "" {
			entry["DescriptionShort"] = d
		}
		fieldOrder = append(fieldOrder, key)
		fieldsCfg[key] = entry
	}

	if len(fieldErrs) > 0 {
		return validationErrJSON("Activity dialog validation failed", fieldErrs)
	}

	cfg := map[string]any{
		"Interface":        ifaces,
		"DescriptionShort": strings.TrimSpace(asString(args["description_short"])),
		"DescriptionLong":  strings.TrimSpace(asString(args["description_long"])),
		"Permission":       strings.TrimSpace(asString(args["permission"])),
		"RequiredLock":     asInt(args["required_lock"]),
		"SubmitAdviceText": strings.TrimSpace(asString(args["submit_advice_text"])),
		"SubmitButtonText": strings.TrimSpace(asString(args["submit_button_text"])),
		"Fields":           fieldsCfg,
		"FieldOrder":       fieldOrder,
	}

	cfgBytes := bytesArg(encodeCanonicalYAML(cfg))
	nowStr := hostNow().UTC().Format("2006-01-02 15:04:05")
	rows, err := dbQuery(`SELECT id FROM pm_activity_dialog WHERE entity_id = ?`, entityID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if len(rows) > 0 {
		_, err = dbExec(`UPDATE pm_activity_dialog SET name = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?`,
			name, cfgBytes, nowStr, uid, asInt64(rows[0]["id"]))
	} else {
		_, err = dbExec(`INSERT INTO pm_activity_dialog (entity_id, name, config, create_time, create_by, change_time, change_by) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			entityID, name, cfgBytes, nowStr, uid, nowStr, uid)
	}
	if err != nil {
		return errJSON(500, "Failed to save activity dialog: "+err.Error())
	}
	if err := upsertEntitySync("ActivityDialog", entityID, nowStr); err != nil {
		return errJSON(500, err.Error())
	}
	return jsonString(map[string]any{"success": true, "entity_id": entityID})
}

func handleDeleteDialog(args map[string]any) string {
	if _, ok := requireAdmin(args); !ok {
		return errJSON(403, "Admin access required")
	}
	entityID := strings.TrimSpace(asString(args["entity_id"]))
	if entityID == "" {
		return errJSON(400, "entity_id is required")
	}
	exists, err := entityExists("pm_activity_dialog", entityID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if !exists {
		return errJSON(404, "Activity dialog not found")
	}
	acts, err := loadActivities()
	if err != nil {
		return errJSON(500, err.Error())
	}
	for _, a := range acts {
		if dlgs, ok := a["activity_dialogs"].([]string); ok {
			for _, did := range dlgs {
				if did == entityID {
					return errJSON(409, fmt.Sprintf("Activity dialog %q is assigned to activity %q", entityID, asString(a["name"])))
				}
			}
		}
	}
	procs, err := loadProcessSummaries()
	if err != nil {
		return errJSON(500, err.Error())
	}
	for _, p := range procs {
		if asString(p["start_activity_dialog"]) == entityID {
			return errJSON(409, fmt.Sprintf("Activity dialog %q is StartActivityDialog of process %q", entityID, asString(p["name"])))
		}
	}
	_, _ = dbExec(`DELETE FROM pm_entity_sync WHERE entity_type = 'ActivityDialog' AND entity_id = ?`, entityID)
	if _, err := dbExec(`DELETE FROM pm_activity_dialog WHERE entity_id = ?`, entityID); err != nil {
		return errJSON(500, err.Error())
	}
	return jsonString(map[string]any{"success": true})
}

func handleSaveTransition(args map[string]any) string {
	uid, ok := requireAdmin(args)
	if !ok {
		return errJSON(403, "Admin access required")
	}
	fieldErrs := map[string]string{}
	entityID := normalizeEntityID(asString(args["entity_id"]), "Transition", fieldErrs)
	name := strings.TrimSpace(asString(args["name"]))
	if name == "" {
		fieldErrs["name"] = "Transition name is required"
	} else if len(name) > 200 {
		fieldErrs["name"] = "Transition name must be 200 characters or fewer"
	}

	condLinking := strings.ToLower(strings.TrimSpace(asString(args["condition_linking"])))
	if condLinking == "" {
		condLinking = "and"
	}
	if condLinking != "and" && condLinking != "or" && condLinking != "xor" {
		fieldErrs["condition_linking"] = "Condition linking must be and, or, or xor"
	}

	rawConds, _ := args["conditions"].([]any)
	condMap := map[string]any{}
	for gi, rc := range rawConds {
		gm := asMap(rc)
		gType := strings.ToLower(strings.TrimSpace(asString(gm["type"])))
		if gType == "" {
			gType = "and"
		}
		if gType != "and" && gType != "or" && gType != "xor" {
			fieldErrs[fmt.Sprintf("conditions[%d].type", gi)] = "Group linking must be and, or, or xor"
		}
		matchersRaw, _ := gm["matchers"].([]any)
		if len(matchersRaw) == 0 {
			fieldErrs[fmt.Sprintf("conditions[%d].matchers", gi)] = "Condition group requires at least one field matcher"
			continue
		}
		fieldsMap := map[string]any{}
		for mi, rm := range matchersRaw {
			mm := asMap(rm)
			field := strings.TrimSpace(asString(mm["field"]))
			mType := strings.TrimSpace(asString(mm["type"]))
			matchVal := asString(mm["match"])
			if field == "" {
				fieldErrs[fmt.Sprintf("conditions[%d].matchers[%d].field", gi, mi)] = "Field name is required"
				continue
			}
			if !validMatcherTypes[mType] {
				fieldErrs[fmt.Sprintf("conditions[%d].matchers[%d].type", gi, mi)] = fmt.Sprintf("Invalid condition matcher type %q", mType)
				continue
			}
			if mType == "Regexp" {
				if _, reErr := regexp.Compile(matchVal); reErr != nil {
					fieldErrs[fmt.Sprintf("conditions[%d].matchers[%d].match", gi, mi)] = fmt.Sprintf("Invalid regular expression: %v", reErr)
					continue
				}
			}
			fieldsMap[field] = map[string]any{
				"Type":  mType,
				"Match": matchVal,
			}
		}
		condMap[strconv.Itoa(gi+1)] = map[string]any{
			"Type":   gType,
			"Fields": fieldsMap,
		}
	}

	if len(fieldErrs) > 0 {
		return validationErrJSON("Transition validation failed", fieldErrs)
	}

	cfg := map[string]any{}
	if len(condMap) > 0 {
		cfg["ConditionLinking"] = condLinking
		cfg["Condition"] = condMap
	}

	cfgBytes := bytesArg(encodeCanonicalYAML(cfg))
	nowStr := hostNow().UTC().Format("2006-01-02 15:04:05")
	rows, err := dbQuery(`SELECT id FROM pm_transition WHERE entity_id = ?`, entityID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if len(rows) > 0 {
		_, err = dbExec(`UPDATE pm_transition SET name = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?`,
			name, cfgBytes, nowStr, uid, asInt64(rows[0]["id"]))
	} else {
		_, err = dbExec(`INSERT INTO pm_transition (entity_id, name, config, create_time, create_by, change_time, change_by) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			entityID, name, cfgBytes, nowStr, uid, nowStr, uid)
	}
	if err != nil {
		return errJSON(500, "Failed to save transition: "+err.Error())
	}
	if err := upsertEntitySync("Transition", entityID, nowStr); err != nil {
		return errJSON(500, err.Error())
	}
	return jsonString(map[string]any{"success": true, "entity_id": entityID})
}

func handleDeleteTransition(args map[string]any) string {
	if _, ok := requireAdmin(args); !ok {
		return errJSON(403, "Admin access required")
	}
	entityID := strings.TrimSpace(asString(args["entity_id"]))
	if entityID == "" {
		return errJSON(400, "entity_id is required")
	}
	exists, err := entityExists("pm_transition", entityID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if !exists {
		return errJSON(404, "Transition not found")
	}
	procs, err := loadProcessSummaries()
	if err != nil {
		return errJSON(500, err.Error())
	}
	for _, p := range procs {
		if paths, ok := p["paths"].([]pathEdgeItem); ok {
			for _, edge := range paths {
				if edge.TransitionEntityID == entityID {
					return errJSON(409, fmt.Sprintf("Transition %q is referenced by process %q", entityID, asString(p["name"])))
				}
			}
		}
	}
	_, _ = dbExec(`DELETE FROM pm_entity_sync WHERE entity_type = 'Transition' AND entity_id = ?`, entityID)
	if _, err := dbExec(`DELETE FROM pm_transition WHERE entity_id = ?`, entityID); err != nil {
		return errJSON(500, err.Error())
	}
	return jsonString(map[string]any{"success": true})
}

func handleSaveTransitionAction(args map[string]any) string {
	uid, ok := requireAdmin(args)
	if !ok {
		return errJSON(403, "Admin access required")
	}
	fieldErrs := map[string]string{}
	entityID := normalizeEntityID(asString(args["entity_id"]), "TransitionAction", fieldErrs)
	name := strings.TrimSpace(asString(args["name"]))
	if name == "" {
		fieldErrs["name"] = "Action name is required"
	} else if len(name) > 200 {
		fieldErrs["name"] = "Action name must be 200 characters or fewer"
	}
	module := strings.TrimSpace(asString(args["module"]))
	if module == "" {
		fieldErrs["module"] = "Action module is required"
	}

	actionCfg := map[string]any{}
	if paramsRaw, ok := args["params"].([]any); ok {
		for i, rp := range paramsRaw {
			pm := asMap(rp)
			k := strings.TrimSpace(asString(pm["key"]))
			v := asString(pm["value"])
			if k == "" {
				fieldErrs[fmt.Sprintf("params[%d].key", i)] = "Parameter key is required"
				continue
			}
			actionCfg[k] = v
		}
	} else if cfgMap := asMap(args["config"]); len(cfgMap) > 0 {
		actionCfg = cfgMap
	}

	if len(fieldErrs) > 0 {
		return validationErrJSON("Transition action validation failed", fieldErrs)
	}

	cfg := map[string]any{
		"Module": module,
		"Config": actionCfg,
	}
	cfgBytes := bytesArg(encodeCanonicalYAML(cfg))
	nowStr := hostNow().UTC().Format("2006-01-02 15:04:05")
	rows, err := dbQuery(`SELECT id FROM pm_transition_action WHERE entity_id = ?`, entityID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if len(rows) > 0 {
		_, err = dbExec(`UPDATE pm_transition_action SET name = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?`,
			name, cfgBytes, nowStr, uid, asInt64(rows[0]["id"]))
	} else {
		_, err = dbExec(`INSERT INTO pm_transition_action (entity_id, name, config, create_time, create_by, change_time, change_by) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			entityID, name, cfgBytes, nowStr, uid, nowStr, uid)
	}
	if err != nil {
		return errJSON(500, "Failed to save transition action: "+err.Error())
	}
	if err := upsertEntitySync("TransitionAction", entityID, nowStr); err != nil {
		return errJSON(500, err.Error())
	}
	return jsonString(map[string]any{"success": true, "entity_id": entityID})
}

func handleDeleteTransitionAction(args map[string]any) string {
	if _, ok := requireAdmin(args); !ok {
		return errJSON(403, "Admin access required")
	}
	entityID := strings.TrimSpace(asString(args["entity_id"]))
	if entityID == "" {
		return errJSON(400, "entity_id is required")
	}
	exists, err := entityExists("pm_transition_action", entityID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if !exists {
		return errJSON(404, "Transition action not found")
	}
	procs, err := loadProcessSummaries()
	if err != nil {
		return errJSON(500, err.Error())
	}
	for _, p := range procs {
		if paths, ok := p["paths"].([]pathEdgeItem); ok {
			for _, edge := range paths {
				for _, aid := range edge.TransitionActions {
					if aid == entityID {
						return errJSON(409, fmt.Sprintf("Transition action %q is referenced by process %q", entityID, asString(p["name"])))
					}
				}
			}
		}
	}
	_, _ = dbExec(`DELETE FROM pm_entity_sync WHERE entity_type = 'TransitionAction' AND entity_id = ?`, entityID)
	if _, err := dbExec(`DELETE FROM pm_transition_action WHERE entity_id = ?`, entityID); err != nil {
		return errJSON(500, err.Error())
	}
	return jsonString(map[string]any{"success": true})
}

// ============================================================
// Read-Only Process Diagram Engine
// ============================================================

func handleProcessDiagram(args map[string]any) string {
	if _, ok := requireAdmin(args); !ok {
		return errJSON(403, "Admin access required")
	}
	entityID := strings.TrimSpace(asString(args["entity_id"]))
	if entityID == "" {
		return errJSON(400, "entity_id is required")
	}

	procs, err := loadProcessSummaries()
	if err != nil {
		return errJSON(500, err.Error())
	}
	var target map[string]any
	for _, p := range procs {
		if asString(p["entity_id"]) == entityID {
			target = p
			break
		}
	}
	if target == nil {
		return errJSON(404, "Process not found")
	}

	acts, err := loadActivities()
	if err != nil {
		return errJSON(500, err.Error())
	}
	dlgs, err := loadDialogs()
	if err != nil {
		return errJSON(500, err.Error())
	}
	trs, err := loadTransitions()
	if err != nil {
		return errJSON(500, err.Error())
	}
	actions, err := loadTransitionActions()
	if err != nil {
		return errJSON(500, err.Error())
	}

	actByID := map[string]map[string]any{}
	for _, a := range acts {
		actByID[asString(a["entity_id"])] = a
	}
	dlgByID := map[string]map[string]any{}
	for _, d := range dlgs {
		dlgByID[asString(d["entity_id"])] = d
	}
	trByID := map[string]map[string]any{}
	for _, tr := range trs {
		trByID[asString(tr["entity_id"])] = tr
	}
	actionByID := map[string]map[string]any{}
	for _, ac := range actions {
		actionByID[asString(ac["entity_id"])] = ac
	}

	startAct := asString(target["start_activity"])
	paths, _ := target["paths"].([]pathEdgeItem)
	layoutMap := asMap(target["layout"])

	involvedSet := map[string]bool{}
	if startAct != "" {
		involvedSet[startAct] = true
	}
	outgoingCount := map[string]int{}
	adj := map[string][]string{}
	for _, e := range paths {
		if e.FromActivity != "" {
			involvedSet[e.FromActivity] = true
			outgoingCount[e.FromActivity]++
		}
		if e.ToActivity != "" {
			involvedSet[e.ToActivity] = true
			adj[e.FromActivity] = append(adj[e.FromActivity], e.ToActivity)
		}
	}
	for aid := range layoutMap {
		if actByID[aid] != nil {
			involvedSet[aid] = true
		}
	}

	// BFS topological layering from StartActivity.
	layer := map[string]int{}
	reachable := map[string]bool{}
	if startAct != "" && involvedSet[startAct] {
		queue := []string{startAct}
		reachable[startAct] = true
		layer[startAct] = 0
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			nextLayer := layer[cur] + 1
			for _, nxt := range adj[cur] {
				if !reachable[nxt] {
					reachable[nxt] = true
					layer[nxt] = nextLayer
					queue = append(queue, nxt)
				}
			}
		}
	}

	// Deterministic node list ordered by reachability + layer + name.
	actIDs := make([]string, 0, len(involvedSet))
	for aid := range involvedSet {
		actIDs = append(actIDs, aid)
	}
	maxLayer := 0
	for _, l := range layer {
		if l > maxLayer {
			maxLayer = l
		}
	}
	for _, aid := range actIDs {
		if !reachable[aid] {
			maxLayer++
			layer[aid] = maxLayer
		}
	}
	sort.Slice(actIDs, func(i, j int) bool {
		li, lj := layer[actIDs[i]], layer[actIDs[j]]
		if li != lj {
			return li < lj
		}
		return actIDs[i] < actIDs[j]
	})

	const nodeW = 220
	const nodeH = 88

	type rawPos struct {
		x int
		y int
	}

	// Resolve stored layout coordinates per node unless uninitialized/all-collapsed.
	storedPositions := make(map[string]rawPos, len(actIDs))
	distinctStored := map[string]bool{}
	for _, aid := range actIDs {
		rawEntry, hasEntry := layoutMap[aid]
		if !hasEntry {
			continue
		}
		pos := asMap(rawEntry)
		vx, okX := lookupCI(pos, "Left", "x")
		vy, okY := lookupCI(pos, "Top", "y")
		lx, parsedX := parseCoordInt(vx)
		ly, parsedY := parseCoordInt(vy)
		if !okX || !parsedX || !okY || !parsedY || lx < 0 || ly < 0 || (lx == 0 && ly == 0) {
			continue
		}
		storedPositions[aid] = rawPos{x: lx, y: ly}
		distinctStored[fmt.Sprintf("%d:%d", lx, ly)] = true
	}
	if len(storedPositions) > 1 && len(distinctStored) <= 1 {
		storedPositions = map[string]rawPos{}
	}

	nodes := make([]map[string]any, 0, len(actIDs))
	warnings := []string{}
	minX, minY := 1000000, 1000000
	hasTerminal := false

	rowInLayer := map[int]int{}
	rawPositions := make(map[string]rawPos, len(actIDs))
	for _, aid := range actIDs {
		var x, y int
		if sp, ok := storedPositions[aid]; ok {
			x, y = sp.x, sp.y
		} else {
			l := layer[aid]
			row := rowInLayer[l]
			rowInLayer[l] = row + 1
			x = 40 + l*280
			y = 50 + row*136
		}
		rawPositions[aid] = rawPos{x: x, y: y}
		if x < minX {
			minX = x
		}
		if y < minY {
			minY = y
		}
	}
	offsetX, offsetY := 0, 0
	if len(actIDs) > 0 {
		if minX < 0 {
			offsetX = 20 - minX
		}
		if minY < 0 {
			offsetY = 20 - minY
		}
	}

	maxX, maxY := 900, 520
	for _, aid := range actIDs {
		p := rawPositions[aid]
		x := p.x + offsetX
		y := p.y + offsetY
		if x+nodeW+140 > maxX {
			maxX = x + nodeW + 140
		}
		if y+nodeH+140 > maxY {
			maxY = y + nodeH + 140
		}

		act := actByID[aid]
		actName := aid
		dlgList := []map[string]any{}
		slaMinutes := 0
		if act != nil {
			actName = asString(act["name"])
			if dlgsIDs, ok := act["activity_dialogs"].([]string); ok {
				for _, did := range dlgsIDs {
					dName := did
					if dObj := dlgByID[did]; dObj != nil {
						dName = asString(dObj["name"])
					}
					dlgList = append(dlgList, map[string]any{"entity_id": did, "name": dName})
				}
			}
			slaMap := asMap(act["sla"])
			slaMinutes = asInt(slaMap["deadline_minutes"])
		} else {
			warnings = append(warnings, fmt.Sprintf("Activity %q is missing from pm_activity", aid))
		}

		isStart := aid == startAct
		isTerminal := outgoingCount[aid] == 0
		if isTerminal {
			hasTerminal = true
		}
		if !reachable[aid] {
			warnings = append(warnings, fmt.Sprintf("Activity %q (%s) is unreachable from StartActivity", actName, aid))
		}

		nodes = append(nodes, map[string]any{
			"entity_id":   aid,
			"name":        actName,
			"x":           x,
			"y":           y,
			"width":       nodeW,
			"height":      nodeH,
			"is_start":    isStart,
			"is_terminal": isTerminal,
			"reachable":   reachable[aid],
			"dialogs":     dlgList,
			"sla_minutes": slaMinutes,
		})
	}
	if len(actIDs) > 0 && !hasTerminal {
		warnings = append(warnings, "Process has no terminal activity (every activity has outgoing transitions)")
	}

	edges := make([]map[string]any, 0, len(paths))
	for _, e := range paths {
		tr := trByID[e.TransitionEntityID]
		trName := e.TransitionEntityID
		hasCond := false
		condLinking := ""
		var condGroups any
		if tr != nil {
			trName = asString(tr["name"])
			hasCond = asBool(tr["has_conditions"])
			condLinking = asString(tr["condition_linking"])
			condGroups = tr["conditions"]
		} else {
			warnings = append(warnings, fmt.Sprintf("Transition %q is missing from pm_transition", e.TransitionEntityID))
		}

		actionSummaries := make([]map[string]any, 0, len(e.TransitionActions))
		for _, aid := range e.TransitionActions {
			if ac := actionByID[aid]; ac != nil {
				actionSummaries = append(actionSummaries, map[string]any{
					"entity_id": aid,
					"name":      asString(ac["name"]),
					"module":    asString(ac["module"]),
				})
			} else {
				actionSummaries = append(actionSummaries, map[string]any{
					"entity_id": aid,
					"name":      aid,
					"module":    "",
				})
			}
		}

		edges = append(edges, map[string]any{
			"id":                   e.FromActivity + "::" + e.TransitionEntityID + "::" + e.ToActivity,
			"source":               e.FromActivity,
			"target":               e.ToActivity,
			"transition_entity_id": e.TransitionEntityID,
			"transition_name":      trName,
			"has_conditions":       hasCond,
			"condition_linking":    condLinking,
			"conditions":           condGroups,
			"action_count":         len(e.TransitionActions),
			"actions":              actionSummaries,
		})
	}

	return jsonString(map[string]any{
		"success":  true,
		"process":  target,
		"nodes":    nodes,
		"edges":    edges,
		"warnings": warnings,
		"width":    maxX,
		"height":   maxY,
	})
}

// ============================================================
// Admin Process Designer Workbench HTML + Script
// ============================================================

func handlePageDesigner(args map[string]any) string {
	if _, ok := requireAdmin(args); !ok {
		return errJSON(403, "Admin access required")
	}

	requestedProc := strings.TrimSpace(asString(args["process"]))
	requestedTab := strings.TrimSpace(asString(args["tab"]))
	var b strings.Builder
	b.WriteString(`<div class="container mx-auto px-4 py-8 min-h-screen" data-testid="process-designer-root" data-initial-process="`)
	b.WriteString(html.EscapeString(requestedProc))
	b.WriteString(`" data-initial-tab="`)
	b.WriteString(html.EscapeString(requestedTab))
	b.WriteString(`">
  <header class="mb-6">
    <div class="sm:flex sm:items-center sm:justify-between gap-4">
      <div class="flex items-center gap-3">
        <a href="/admin/processes" class="gk-btn-secondary">
          <i class="fa-solid fa-arrow-left mr-2" aria-hidden="true"></i>Processes
        </a>
        <div>
          <h1 class="text-3xl font-bold gk-heading" data-testid="process-designer-title">
            <span class="gk-text-gradient">Process Designer</span>
          </h1>
          <p class="text-sm mt-1" style="color: var(--gk-text-muted);">
            Create, validate, and visualize OTRS workflow processes, activities, dialogs, transitions, and actions.
          </p>
        </div>
      </div>
      <div class="mt-3 sm:mt-0 flex items-center gap-2">
        <a href="/admin/processes/import" class="gk-btn-secondary text-sm">Import YAML</a>
        <a href="/admin/process-templates" class="gk-btn-secondary text-sm">Templates</a>
      </div>
    </div>
  </header>

  <div id="designerGlobalNotice" class="hidden mb-4 p-3 rounded text-sm"></div>

  <!-- Navigation Tabs -->
  <nav class="flex flex-wrap gap-2 mb-6 border-b pb-3" style="border-color: var(--gk-border-subtle);" aria-label="Process Designer Sections">
    <button type="button" data-tab="processes" data-testid="designer-tab-processes" class="pd-tab-btn gk-btn-neon text-sm">Processes</button>
    <button type="button" data-tab="diagram" data-testid="designer-tab-diagram" class="pd-tab-btn gk-btn-secondary text-sm">Visual Designer</button>
    <button type="button" data-tab="activities" data-testid="designer-tab-activities" class="pd-tab-btn gk-btn-secondary text-sm">Activities</button>
    <button type="button" data-tab="dialogs" data-testid="designer-tab-dialogs" class="pd-tab-btn gk-btn-secondary text-sm">Activity Dialogs</button>
    <button type="button" data-tab="transitions" data-testid="designer-tab-transitions" class="pd-tab-btn gk-btn-secondary text-sm">Transitions</button>
    <button type="button" data-tab="actions" data-testid="designer-tab-actions" class="pd-tab-btn gk-btn-secondary text-sm">Transition Actions</button>
  </nav>

  <!-- Tab: Processes -->
  <section id="tab-processes" class="pd-tab-panel space-y-6">
    <div class="grid grid-cols-1 lg:grid-cols-5 gap-6">
      <div class="lg:col-span-3 gk-card-glow rounded-lg overflow-hidden">
        <div class="p-4 border-b flex items-center justify-between" style="border-color: var(--gk-border-subtle);">
          <h2 class="text-base font-semibold" style="color: var(--gk-text-primary);">Workflow Processes</h2>
          <button type="button" onclick="pdNewProcess()" class="gk-btn-secondary text-xs py-1 px-2.5">New Process</button>
        </div>
        <div class="overflow-x-auto">
          <table class="gk-table">
            <thead>
              <tr>
                <th>Name / ID</th>
                <th>State</th>
                <th>Start</th>
                <th class="text-right">Actions</th>
              </tr>
            </thead>
            <tbody id="pdProcessesBody"></tbody>
          </table>
        </div>
      </div>

      <div class="lg:col-span-2 gk-card-glow p-5">
        <h3 id="pdProcessFormHeading" class="text-base font-semibold mb-4" style="color: var(--gk-text-primary);">Create / Edit Process</h3>
        <div id="processFormError" data-testid="process-form-error" class="hidden mb-3 p-2.5 rounded text-xs"></div>
        <form id="pdProcessForm" class="space-y-3" onsubmit="return pdSubmitProcess(event)">
          <div>
            <label for="pdProcEntityID" class="form-label">Entity ID</label>
            <input id="pdProcEntityID" type="text" class="gk-input-neon w-full mt-1" placeholder="Auto-generated if blank">
          </div>
          <div>
            <label for="pdProcName" class="form-label">Name</label>
            <input id="pdProcName" type="text" required class="gk-input-neon w-full mt-1" placeholder="e.g. Incident Triage">
          </div>
          <div class="grid grid-cols-2 gap-3">
            <div>
              <label for="pdProcState" class="form-label">State</label>
              <select id="pdProcState" class="gk-select-neon w-full mt-1">
                <option value="S1">S1 - Active</option>
                <option value="S2">S2 - Inactive</option>
                <option value="S3">S3 - FadeAway</option>
              </select>
            </div>
            <div>
              <label for="pdProcStartAct" class="form-label">Start Activity</label>
              <select id="pdProcStartAct" required class="gk-select-neon w-full mt-1"></select>
            </div>
          </div>
          <div>
            <label for="pdProcStartDlg" class="form-label">Start Activity Dialog (optional)</label>
            <select id="pdProcStartDlg" class="gk-select-neon w-full mt-1"></select>
          </div>
          <div>
            <label for="pdProcDesc" class="form-label">Description</label>
            <textarea id="pdProcDesc" rows="2" class="gk-input-neon w-full mt-1"></textarea>
          </div>
          <div>
            <div class="flex items-center justify-between mb-1">
              <label class="form-label">Transition Paths</label>
              <button type="button" id="pdAddPathRowBtn" onclick="pdAddPathRow()" class="gk-btn-secondary text-xs py-0.5 px-2">+ Add Path</button>
            </div>
            <div id="pdPathRows" class="space-y-2"></div>
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <button type="button" onclick="pdNewProcess()" class="gk-btn-secondary text-sm">Reset</button>
            <button type="submit" id="pdSaveProcessBtn" data-testid="pd-save-process-btn" class="gk-btn-neon text-sm">Save Process</button>
          </div>
        </form>
      </div>
    </div>
  </section>

  <!-- Tab: Visual Diagram Designer -->
  <section id="tab-diagram" class="pd-tab-panel hidden space-y-4">
    <div class="gk-card-glow p-4 flex flex-wrap items-center justify-between gap-3">
      <div class="flex flex-wrap items-center gap-2.5">
        <label for="pdDiagramProcessSelect" class="form-label mb-0">Process:</label>
        <select id="pdDiagramProcessSelect" data-testid="diagram-process-select" class="gk-select-neon text-sm w-60" onchange="pdHandleDiagramProcessSelect(this.value)"></select>
        <span class="gk-badge-accent text-xs px-2.5 py-1 rounded" data-testid="diagram-mode-badge">Visual Canvas</span>
        <span id="pdDirtyBadge" data-testid="diagram-dirty-badge" class="hidden text-xs px-2.5 py-1 rounded font-medium" style="background: rgba(245, 158, 11, 0.16); border: 1px solid #f59e0b; color: var(--gk-text-primary);">Unsaved changes</span>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <button type="button" id="pdUndoBtn" onclick="pdUndoCanvas()" class="gk-btn-secondary text-xs py-1 px-2.5" data-testid="diagram-undo-btn" disabled title="Undo (Ctrl+Z)">Undo</button>
        <button type="button" id="pdRedoBtn" onclick="pdRedoCanvas()" class="gk-btn-secondary text-xs py-1 px-2.5" data-testid="diagram-redo-btn" disabled title="Redo (Ctrl+Y)">Redo</button>
        <label class="inline-flex items-center gap-1.5 text-xs px-2 cursor-pointer" style="color: var(--gk-text-secondary);">
          <input type="checkbox" id="pdSnapGrid" data-testid="diagram-snap-toggle" checked>
          Snap 20px
        </label>
        <button type="button" onclick="pdAutoLayoutCanvas()" class="gk-btn-secondary text-xs py-1 px-2.5" data-testid="diagram-auto-layout-btn">Auto-Layout</button>
        <span class="border-l h-5 mx-0.5" style="border-color: var(--gk-border-subtle);"></span>
        <button type="button" onclick="pdZoomDiagram(0.85)" class="gk-btn-secondary text-xs py-1 px-2.5" data-testid="diagram-zoom-out">-</button>
        <button type="button" onclick="pdResetZoom()" class="gk-btn-secondary text-xs py-1 px-2.5" data-testid="diagram-zoom-reset">100%</button>
        <button type="button" onclick="pdZoomDiagram(1.18)" class="gk-btn-secondary text-xs py-1 px-2.5" data-testid="diagram-zoom-in">+</button>
        <span class="border-l h-5 mx-0.5" style="border-color: var(--gk-border-subtle);"></span>
        <button type="button" id="pdDiscardCanvasBtn" onclick="pdDiscardCanvas()" class="gk-btn-secondary text-xs py-1 px-2.5" data-testid="diagram-discard-btn" disabled>Discard</button>
        <button type="button" id="pdSaveCanvasBtn" onclick="pdSaveCanvas()" class="gk-btn-neon text-xs py-1 px-3" data-testid="diagram-save-btn">Save Canvas</button>
      </div>
    </div>
    <div id="pdDiagramWarnings" data-testid="diagram-warnings" class="hidden p-3 rounded text-xs"></div>
    <div class="grid grid-cols-1 lg:grid-cols-12 gap-4">
      <aside class="lg:col-span-2 gk-card-glow p-3 flex flex-col gap-2" data-testid="diagram-palette" style="max-height: 620px;">
        <div class="flex items-center justify-between gap-2 pb-2 border-b" style="border-color: var(--gk-border-subtle);">
          <h3 class="text-xs font-semibold uppercase tracking-wider" style="color: var(--gk-text-muted);">Activity Palette</h3>
          <button type="button" onclick="pdToggleQuickActivity()" class="gk-btn-secondary text-xs py-0.5 px-2" data-testid="palette-quick-create-toggle">+ New</button>
        </div>
        <div id="pdPaletteQuickBox" class="hidden p-2 rounded border space-y-1.5" style="border-color: var(--gk-border-subtle); background: var(--gk-bg-subtle);">
          <input id="pdPaletteQuickName" type="text" class="gk-input-neon text-xs w-full" placeholder="Activity name" data-testid="palette-quick-create-name">
          <div class="flex justify-end gap-1">
            <button type="button" onclick="pdToggleQuickActivity(false)" class="gk-btn-secondary text-xs py-0.5 px-2">Cancel</button>
            <button type="button" onclick="pdCreateQuickActivity()" class="gk-btn-neon text-xs py-0.5 px-2" data-testid="palette-quick-create-save">Create</button>
          </div>
        </div>
        <p class="text-[11px]" style="color: var(--gk-text-muted);">Drag an activity onto the canvas or click + to add.</p>
        <div id="pdPaletteList" class="overflow-y-auto space-y-1.5 pr-1 flex-1"></div>
      </aside>
      <div class="lg:col-span-7 gk-card-glow p-3 overflow-auto" data-testid="diagram-canvas-wrap" style="min-height: 520px; max-height: 620px;">
        <svg id="processDiagramSVG" data-testid="process-diagram-svg" class="w-full select-none" style="min-height: 490px; background: var(--gk-bg-subtle); border-radius: 0.5rem;"></svg>
      </div>
      <div class="lg:col-span-3 gk-card-glow p-4 overflow-y-auto" style="max-height: 620px;">
        <h3 class="text-sm font-semibold mb-2 uppercase tracking-wider" style="color: var(--gk-text-muted);">Inspector</h3>
        <div id="diagramInspector" data-testid="diagram-inspector" class="text-xs space-y-3" style="color: var(--gk-text-secondary);">
          Select an activity node or transition edge on the diagram, drag nodes to reposition, or drag from a node's output port to connect transitions.
        </div>
      </div>
    </div>
  </section>

  <!-- Tab: Activities -->
  <section id="tab-activities" class="pd-tab-panel hidden space-y-6">
    <div class="grid grid-cols-1 lg:grid-cols-5 gap-6">
      <div class="lg:col-span-3 gk-card-glow rounded-lg overflow-hidden">
        <div class="p-4 border-b flex items-center justify-between" style="border-color: var(--gk-border-subtle);">
          <h2 class="text-base font-semibold" style="color: var(--gk-text-primary);">Activities</h2>
          <button type="button" onclick="pdNewActivity()" class="gk-btn-secondary text-xs py-1 px-2.5">New Activity</button>
        </div>
        <div class="overflow-x-auto">
          <table class="gk-table">
            <thead>
              <tr>
                <th>Name / ID</th>
                <th>Dialogs</th>
                <th>Step SLA</th>
                <th class="text-right">Actions</th>
              </tr>
            </thead>
            <tbody id="pdActivitiesBody"></tbody>
          </table>
        </div>
      </div>
      <div class="lg:col-span-2 gk-card-glow p-5">
        <h3 class="text-base font-semibold mb-4" style="color: var(--gk-text-primary);">Create / Edit Activity</h3>
        <div id="activityFormError" data-testid="activity-form-error" class="hidden mb-3 p-2.5 rounded text-xs"></div>
        <form id="pdActivityForm" class="space-y-3" onsubmit="return pdSubmitActivity(event)">
          <div>
            <label for="pdActEntityID" class="form-label">Entity ID</label>
            <input id="pdActEntityID" type="text" class="gk-input-neon w-full mt-1" placeholder="Auto-generated if blank">
          </div>
          <div>
            <label for="pdActName" class="form-label">Name</label>
            <input id="pdActName" type="text" required class="gk-input-neon w-full mt-1" placeholder="e.g. Initial Review">
          </div>
          <div>
            <label class="form-label">Assigned Activity Dialogs</label>
            <div id="pdActDialogsBox" class="max-h-36 overflow-y-auto p-2 rounded border space-y-1" style="border-color: var(--gk-border-subtle); background: var(--gk-bg-subtle);"></div>
          </div>
          <div class="grid grid-cols-2 gap-3">
            <div>
              <label for="pdActSLADeadline" class="form-label">Step SLA (min)</label>
              <input id="pdActSLADeadline" type="number" min="0" value="0" class="gk-input-neon w-full mt-1">
            </div>
            <div>
              <label for="pdActSLANotify" class="form-label">Warning at (%)</label>
              <input id="pdActSLANotify" type="number" min="0" max="99" value="0" class="gk-input-neon w-full mt-1">
            </div>
          </div>
          <div class="grid grid-cols-2 gap-3">
            <div>
              <label for="pdActSLACalendar" class="form-label">Calendar override</label>
              <input id="pdActSLACalendar" type="text" class="gk-input-neon w-full mt-1" placeholder="Optional calendar name">
            </div>
            <div>
              <label for="pdActSLAID" class="form-label">Ticket SLA</label>
              <select id="pdActSLAID" class="gk-select-neon w-full mt-1"></select>
            </div>
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <button type="button" onclick="pdNewActivity()" class="gk-btn-secondary text-sm">Reset</button>
            <button type="submit" id="pdSaveActivityBtn" data-testid="pd-save-activity-btn" class="gk-btn-neon text-sm">Save Activity</button>
          </div>
        </form>
      </div>
    </div>
  </section>

  <!-- Tab: Activity Dialogs -->
  <section id="tab-dialogs" class="pd-tab-panel hidden space-y-6">
    <div class="grid grid-cols-1 lg:grid-cols-5 gap-6">
      <div class="lg:col-span-3 gk-card-glow rounded-lg overflow-hidden">
        <div class="p-4 border-b flex items-center justify-between" style="border-color: var(--gk-border-subtle);">
          <h2 class="text-base font-semibold" style="color: var(--gk-text-primary);">Activity Dialogs</h2>
          <button type="button" onclick="pdNewDialog()" class="gk-btn-secondary text-xs py-1 px-2.5">New Dialog</button>
        </div>
        <div class="overflow-x-auto">
          <table class="gk-table">
            <thead>
              <tr>
                <th>Name / ID</th>
                <th>Interfaces</th>
                <th>Fields</th>
                <th class="text-right">Actions</th>
              </tr>
            </thead>
            <tbody id="pdDialogsBody"></tbody>
          </table>
        </div>
      </div>
      <div class="lg:col-span-2 gk-card-glow p-5">
        <h3 class="text-base font-semibold mb-4" style="color: var(--gk-text-primary);">Create / Edit Activity Dialog</h3>
        <div id="dialogFormError" data-testid="dialog-form-error" class="hidden mb-3 p-2.5 rounded text-xs"></div>
        <form id="pdDialogForm" class="space-y-3" onsubmit="return pdSubmitDialog(event)">
          <div>
            <label for="pdDlgEntityID" class="form-label">Entity ID</label>
            <input id="pdDlgEntityID" type="text" class="gk-input-neon w-full mt-1" placeholder="Auto-generated if blank">
          </div>
          <div>
            <label for="pdDlgName" class="form-label">Name</label>
            <input id="pdDlgName" type="text" required class="gk-input-neon w-full mt-1" placeholder="e.g. Triage Form">
          </div>
          <div>
            <label class="form-label">Interfaces</label>
            <div class="flex gap-4 mt-1 text-sm">
              <label class="inline-flex items-center gap-1.5"><input type="checkbox" id="pdDlgAgentIf" checked> AgentInterface</label>
              <label class="inline-flex items-center gap-1.5"><input type="checkbox" id="pdDlgCustIf"> CustomerInterface</label>
            </div>
          </div>
          <div class="grid grid-cols-2 gap-3">
            <div>
              <label for="pdDlgDescShort" class="form-label">Short Description</label>
              <input id="pdDlgDescShort" type="text" class="gk-input-neon w-full mt-1">
            </div>
            <div>
              <label for="pdDlgSubmitText" class="form-label">Submit Button Text</label>
              <input id="pdDlgSubmitText" type="text" class="gk-input-neon w-full mt-1" placeholder="Submit">
            </div>
          </div>
          <div>
            <div class="flex items-center justify-between mb-1">
              <label class="form-label">Dialog Fields</label>
              <button type="button" id="pdAddDialogFieldBtn" onclick="pdAddDialogFieldRow()" class="gk-btn-secondary text-xs py-0.5 px-2">+ Add Field</button>
            </div>
            <div id="pdDlgFieldsBox" class="space-y-2"></div>
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <button type="button" onclick="pdNewDialog()" class="gk-btn-secondary text-sm">Reset</button>
            <button type="submit" id="pdSaveDialogBtn" data-testid="pd-save-dialog-btn" class="gk-btn-neon text-sm">Save Dialog</button>
          </div>
        </form>
      </div>
    </div>
  </section>

  <!-- Tab: Transitions -->
  <section id="tab-transitions" class="pd-tab-panel hidden space-y-6">
    <div class="grid grid-cols-1 lg:grid-cols-5 gap-6">
      <div class="lg:col-span-3 gk-card-glow rounded-lg overflow-hidden">
        <div class="p-4 border-b flex items-center justify-between" style="border-color: var(--gk-border-subtle);">
          <h2 class="text-base font-semibold" style="color: var(--gk-text-primary);">Transitions</h2>
          <button type="button" onclick="pdNewTransition()" class="gk-btn-secondary text-xs py-1 px-2.5">New Transition</button>
        </div>
        <div class="overflow-x-auto">
          <table class="gk-table">
            <thead>
              <tr>
                <th>Name / ID</th>
                <th>Linking</th>
                <th>Conditions</th>
                <th class="text-right">Actions</th>
              </tr>
            </thead>
            <tbody id="pdTransitionsBody"></tbody>
          </table>
        </div>
      </div>
      <div class="lg:col-span-2 gk-card-glow p-5">
        <h3 class="text-base font-semibold mb-4" style="color: var(--gk-text-primary);">Create / Edit Transition</h3>
        <div id="transitionFormError" data-testid="transition-form-error" class="hidden mb-3 p-2.5 rounded text-xs"></div>
        <form id="pdTransitionForm" class="space-y-3" onsubmit="return pdSubmitTransition(event)">
          <div>
            <label for="pdTrEntityID" class="form-label">Entity ID</label>
            <input id="pdTrEntityID" type="text" class="gk-input-neon w-full mt-1" placeholder="Auto-generated if blank">
          </div>
          <div>
            <label for="pdTrName" class="form-label">Name</label>
            <input id="pdTrName" type="text" required class="gk-input-neon w-full mt-1" placeholder="e.g. Approve High Priority">
          </div>
          <div>
            <label for="pdTrLinking" class="form-label">Condition Linking</label>
            <select id="pdTrLinking" class="gk-select-neon w-full mt-1">
              <option value="and">and</option>
              <option value="or">or</option>
              <option value="xor">xor</option>
            </select>
          </div>
          <div>
            <div class="flex items-center justify-between mb-1">
              <label class="form-label">Field Match Conditions</label>
              <button type="button" id="pdAddCondRowBtn" onclick="pdAddConditionRow()" class="gk-btn-secondary text-xs py-0.5 px-2">+ Add Condition</button>
            </div>
            <div id="pdTrConditionsBox" class="space-y-2"></div>
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <button type="button" onclick="pdNewTransition()" class="gk-btn-secondary text-sm">Reset</button>
            <button type="submit" id="pdSaveTransitionBtn" data-testid="pd-save-transition-btn" class="gk-btn-neon text-sm">Save Transition</button>
          </div>
        </form>
      </div>
    </div>
  </section>

  <!-- Tab: Transition Actions -->
  <section id="tab-actions" class="pd-tab-panel hidden space-y-6">
    <div class="grid grid-cols-1 lg:grid-cols-5 gap-6">
      <div class="lg:col-span-3 gk-card-glow rounded-lg overflow-hidden">
        <div class="p-4 border-b flex items-center justify-between" style="border-color: var(--gk-border-subtle);">
          <h2 class="text-base font-semibold" style="color: var(--gk-text-primary);">Transition Actions</h2>
          <button type="button" onclick="pdNewAction()" class="gk-btn-secondary text-xs py-1 px-2.5">New Action</button>
        </div>
        <div class="overflow-x-auto">
          <table class="gk-table">
            <thead>
              <tr>
                <th>Name / ID</th>
                <th>Module</th>
                <th>Parameters</th>
                <th class="text-right">Actions</th>
              </tr>
            </thead>
            <tbody id="pdActionsBody"></tbody>
          </table>
        </div>
      </div>
      <div class="lg:col-span-2 gk-card-glow p-5">
        <h3 class="text-base font-semibold mb-4" style="color: var(--gk-text-primary);">Create / Edit Transition Action</h3>
        <div id="actionFormError" data-testid="action-form-error" class="hidden mb-3 p-2.5 rounded text-xs"></div>
        <form id="pdActionForm" class="space-y-3" onsubmit="return pdSubmitAction(event)">
          <div>
            <label for="pdActnEntityID" class="form-label">Entity ID</label>
            <input id="pdActnEntityID" type="text" class="gk-input-neon w-full mt-1" placeholder="Auto-generated if blank">
          </div>
          <div>
            <label for="pdActnName" class="form-label">Name</label>
            <input id="pdActnName" type="text" required class="gk-input-neon w-full mt-1" placeholder="e.g. Stamp Approved Title">
          </div>
          <div>
            <label for="pdActnModule" class="form-label">Module</label>
            <select id="pdActnModule" required class="gk-select-neon w-full mt-1"></select>
          </div>
          <div>
            <div class="flex items-center justify-between mb-1">
              <label class="form-label">Config Parameters</label>
              <button type="button" id="pdAddParamRowBtn" onclick="pdAddActionParamRow()" class="gk-btn-secondary text-xs py-0.5 px-2">+ Add Param</button>
            </div>
            <div id="pdActnParamsBox" class="space-y-2"></div>
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <button type="button" onclick="pdNewAction()" class="gk-btn-secondary text-sm">Reset</button>
            <button type="submit" id="pdSaveActionBtn" data-testid="pd-save-action-btn" class="gk-btn-neon text-sm">Save Action</button>
          </div>
        </form>
      </div>
    </div>
  </section>
</div>

<script>
const pdState = {
  processes: [],
  activities: [],
  dialogs: [],
  transitions: [],
  actions: [],
  options: {},
  diagramZoom: 1,
  lastDiagram: null,
  activeTab: 'processes'
};

function escHtml(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

function showBoxErr(id, data) {
  const el = document.getElementById(id);
  if (!el) return;
  if (!data) {
    el.classList.add('hidden');
    el.innerHTML = '';
    return;
  }
  let msg = escHtml(data.error || 'Request failed');
  if (data.field_errors && typeof data.field_errors === 'object') {
    const details = Object.entries(data.field_errors).map(([k, v]) => '<li><code>' + escHtml(k) + '</code>: ' + escHtml(v) + '</li>').join('');
    if (details) msg += '<ul class="list-disc pl-4 mt-1">' + details + '</ul>';
  }
  el.innerHTML = msg;
  el.style.background = 'rgba(var(--gk-error-rgb), 0.12)';
  el.style.border = '1px solid var(--gk-error)';
  el.style.color = 'var(--gk-error)';
  el.classList.remove('hidden');
}

function showNotice(msg, isError) {
  const el = document.getElementById('designerGlobalNotice');
  if (!el) return;
  if (!msg) {
    el.classList.add('hidden');
    return;
  }
  el.textContent = msg;
  el.style.background = isError ? 'rgba(var(--gk-error-rgb), 0.12)' : 'var(--gk-success-subtle)';
  el.style.border = '1px solid ' + (isError ? 'var(--gk-error)' : 'var(--gk-success)');
  el.style.color = isError ? 'var(--gk-error)' : 'var(--gk-success)';
  el.classList.remove('hidden');
}

function pdSwitchTab(tabName) {
  pdState.activeTab = tabName;
  document.querySelectorAll('.pd-tab-panel').forEach(el => el.classList.add('hidden'));
  const target = document.getElementById('tab-' + tabName);
  if (target) target.classList.remove('hidden');
  document.querySelectorAll('.pd-tab-btn').forEach(btn => {
    const active = btn.getAttribute('data-tab') === tabName;
    btn.classList.toggle('gk-btn-neon', active);
    btn.classList.toggle('gk-btn-secondary', !active);
  });
  if (tabName === 'diagram') {
    const sel = document.getElementById('pdDiagramProcessSelect');
    if (sel && sel.value) {
      if (pdCanvas.processId === sel.value && pdCanvas.dirty) {
        pdRenderPalette();
        pdRenderSVGDiagram();
        pdRenderInspector();
      } else {
        pdLoadDiagram(sel.value);
      }
    } else {
      pdRenderPalette();
      pdRenderInspector();
    }
  }
}

document.querySelectorAll('.pd-tab-btn').forEach(btn => {
  btn.addEventListener('click', () => pdSwitchTab(btn.getAttribute('data-tab')));
});

async function pdLoadOverview(preferredProcessId) {
  try {
    const resp = await fetch('/api/plugins/process-designer/overview', { credentials: 'same-origin' });
    const data = await resp.json();
    if (!resp.ok || !data.success) {
      showNotice(data.error || 'Failed to load Process Designer data', true);
      return;
    }
    pdState.processes = data.processes || [];
    pdState.activities = data.activities || [];
    pdState.dialogs = data.dialogs || [];
    pdState.transitions = data.transitions || [];
    pdState.actions = data.transition_actions || [];
    pdState.options = data.options || {};
    pdRenderAll(preferredProcessId);
  } catch (err) {
    showNotice(err && err.message ? err.message : 'Failed to load Process Designer', true);
  }
}

function pdRenderAll(preferredProcessId) {
  pdRenderProcesses();
  pdRenderActivities();
  pdRenderDialogs();
  pdRenderTransitions();
  pdRenderActions();
  pdPopulateSelects(preferredProcessId);
  pdRenderPalette();
}

function pdPopulateSelects(preferredProcessId) {
  const actOpts = '<option value="">-- Select Activity --</option>' +
    pdState.activities.map(a => '<option value="' + escHtml(a.entity_id) + '">' + escHtml(a.name) + ' (' + escHtml(a.entity_id) + ')</option>').join('');
  const startActEl = document.getElementById('pdProcStartAct');
  const prevStart = startActEl.value;
  startActEl.innerHTML = actOpts;
  if (prevStart) startActEl.value = prevStart;

  const dlgOpts = '<option value="">-- None --</option>' +
    pdState.dialogs.map(d => '<option value="' + escHtml(d.entity_id) + '">' + escHtml(d.name) + ' (' + escHtml(d.entity_id) + ')</option>').join('');
  const startDlgEl = document.getElementById('pdProcStartDlg');
  const prevDlg = startDlgEl.value;
  startDlgEl.innerHTML = dlgOpts;
  if (prevDlg) startDlgEl.value = prevDlg;

  const actDlgBox = document.getElementById('pdActDialogsBox');
  const checkedDlgs = new Set(Array.from(actDlgBox.querySelectorAll('input:checked')).map(i => i.value));
  actDlgBox.innerHTML = pdState.dialogs.length === 0
    ? '<span class="text-xs" style="color: var(--gk-text-muted);">No dialogs created yet.</span>'
    : pdState.dialogs.map(d => '<label class="flex items-center gap-2 text-xs"><input type="checkbox" value="' + escHtml(d.entity_id) + '"' + (checkedDlgs.has(d.entity_id) ? ' checked' : '') + '> <span>' + escHtml(d.name) + ' <code>(' + escHtml(d.entity_id) + ')</code></span></label>').join('');

  const slaSel = document.getElementById('pdActSLAID');
  const prevSla = slaSel.value;
  const slas = pdState.options.slas || [];
  slaSel.innerHTML = '<option value="0">-- None --</option>' + slas.map(s => '<option value="' + s.id + '">' + escHtml(s.name) + '</option>').join('');
  if (prevSla) slaSel.value = prevSla;

  const modSel = document.getElementById('pdActnModule');
  const prevMod = modSel.value;
  const mods = pdState.options.action_modules || ['TicketTitleSet', 'TicketStateSet', 'TicketArticleCreate'];
  modSel.innerHTML = mods.map(m => '<option value="' + escHtml(m) + '">' + escHtml(m) + '</option>').join('');
  if (prevMod) modSel.value = prevMod;

  const diagSel = document.getElementById('pdDiagramProcessSelect');
  const prevDiag = preferredProcessId || diagSel.value;
  diagSel.innerHTML = pdState.processes.length === 0
    ? '<option value="">-- No Processes --</option>'
    : pdState.processes.map(p => '<option value="' + escHtml(p.entity_id) + '">' + escHtml(p.name) + ' (' + escHtml(p.entity_id) + ')</option>').join('');
  if (prevDiag && pdState.processes.some(p => p.entity_id === prevDiag)) {
    diagSel.value = prevDiag;
  }
}

function pdRenderProcesses() {
  const tbody = document.getElementById('pdProcessesBody');
  if (pdState.processes.length === 0) {
    tbody.innerHTML = '<tr><td colspan="4" class="text-center text-sm py-6" style="color: var(--gk-text-muted);">No processes defined yet.</td></tr>';
    return;
  }
  tbody.innerHTML = pdState.processes.map(p =>
    '<tr data-testid="pd-process-row-' + escHtml(p.entity_id) + '">' +
      '<td><div class="font-medium">' + escHtml(p.name) + '</div><code class="text-xs">' + escHtml(p.entity_id) + '</code></td>' +
      '<td><span class="gk-badge-neutral text-xs px-2 py-0.5 rounded">' + escHtml(p.state_label) + '</span></td>' +
      '<td><code class="text-xs">' + escHtml(p.start_activity || '-') + '</code></td>' +
      '<td class="text-right whitespace-nowrap space-x-1">' +
        '<button type="button" onclick="pdOpenDiagram(\'' + escHtml(p.entity_id) + '\')" class="gk-btn-secondary text-xs py-1 px-2">Diagram</button>' +
        '<button type="button" onclick="pdEditProcess(\'' + escHtml(p.entity_id) + '\')" class="gk-btn-secondary text-xs py-1 px-2">Edit</button>' +
        '<button type="button" onclick="pdDeleteEntity(\'processes\', \'' + escHtml(p.entity_id) + '\')" class="gk-btn-danger-outline text-xs py-1 px-2">Delete</button>' +
      '</td>' +
    '</tr>'
  ).join('');
}

function pdNewProcess() {
  document.getElementById('pdProcessForm').reset();
  document.getElementById('pdProcEntityID').value = '';
  document.getElementById('pdPathRows').innerHTML = '';
  showBoxErr('processFormError', null);
}

function pdEditProcess(entityID) {
  const p = pdState.processes.find(x => x.entity_id === entityID);
  if (!p) return;
  document.getElementById('pdProcEntityID').value = p.entity_id;
  document.getElementById('pdProcName').value = p.name;
  document.getElementById('pdProcState').value = p.state_entity_id || 'S1';
  document.getElementById('pdProcStartAct').value = p.start_activity || '';
  document.getElementById('pdProcStartDlg').value = p.start_activity_dialog || '';
  document.getElementById('pdProcDesc').value = p.description || '';
  const box = document.getElementById('pdPathRows');
  box.innerHTML = '';
  (p.paths || []).forEach(edge => pdAddPathRow(edge));
  showBoxErr('processFormError', null);
}

function pdAddPathRow(edge) {
  const box = document.getElementById('pdPathRows');
  const div = document.createElement('div');
  div.className = 'p-2 rounded border space-y-1.5 pd-path-row';
  div.style.borderColor = 'var(--gk-border-subtle)';
  div.style.background = 'var(--gk-bg-subtle)';
  const actOpts = '<option value="">-- Activity --</option>' + pdState.activities.map(a => '<option value="' + escHtml(a.entity_id) + '">' + escHtml(a.name) + '</option>').join('');
  const trOpts = '<option value="">-- Transition --</option>' + pdState.transitions.map(t => '<option value="' + escHtml(t.entity_id) + '">' + escHtml(t.name) + '</option>').join('');
  const actnOpts = pdState.actions.map(ac => '<option value="' + escHtml(ac.entity_id) + '">' + escHtml(ac.name) + '</option>').join('');
  div.innerHTML =
    '<div class="grid grid-cols-3 gap-1.5">' +
      '<select class="gk-select-neon text-xs pd-path-from">' + actOpts + '</select>' +
      '<select class="gk-select-neon text-xs pd-path-tr">' + trOpts + '</select>' +
      '<select class="gk-select-neon text-xs pd-path-to">' + actOpts + '</select>' +
    '</div>' +
    '<div class="flex items-center justify-between gap-2">' +
      '<select multiple class="gk-select-neon text-xs w-full pd-path-actions" style="min-height: 44px;">' + actnOpts + '</select>' +
      '<button type="button" onclick="this.closest(\'.pd-path-row\').remove()" class="gk-btn-danger-outline text-xs py-1 px-2">Remove</button>' +
    '</div>';
  box.appendChild(div);
  if (edge) {
    div.querySelector('.pd-path-from').value = edge.from_activity || '';
    div.querySelector('.pd-path-tr').value = edge.transition_entity_id || '';
    div.querySelector('.pd-path-to').value = edge.to_activity || '';
    const actSel = div.querySelector('.pd-path-actions');
    const chosen = new Set(edge.transition_actions || []);
    Array.from(actSel.options).forEach(opt => { if (chosen.has(opt.value)) opt.selected = true; });
  }
}

async function pdSubmitProcess(event) {
  if (event) event.preventDefault();
  showBoxErr('processFormError', null);
  const paths = Array.from(document.querySelectorAll('#pdPathRows .pd-path-row')).map(row => ({
    from_activity: row.querySelector('.pd-path-from').value,
    transition_entity_id: row.querySelector('.pd-path-tr').value,
    to_activity: row.querySelector('.pd-path-to').value,
    transition_actions: Array.from(row.querySelector('.pd-path-actions').selectedOptions).map(o => o.value)
  }));
  const payload = {
    entity_id: document.getElementById('pdProcEntityID').value.trim(),
    name: document.getElementById('pdProcName').value.trim(),
    state_entity_id: document.getElementById('pdProcState').value,
    start_activity: document.getElementById('pdProcStartAct').value,
    start_activity_dialog: document.getElementById('pdProcStartDlg').value,
    description: document.getElementById('pdProcDesc').value.trim(),
    paths: paths
  };
  const resp = await fetch('/api/plugins/process-designer/processes', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
    credentials: 'same-origin',
    body: JSON.stringify(payload)
  });
  const data = await resp.json();
  if (!resp.ok || !data.success) {
    showBoxErr('processFormError', data);
    return false;
  }
  showNotice('Saved process ' + data.entity_id, false);
  await pdLoadOverview(data.entity_id);
  return false;
}

function pdRenderActivities() {
  const tbody = document.getElementById('pdActivitiesBody');
  if (pdState.activities.length === 0) {
    tbody.innerHTML = '<tr><td colspan="4" class="text-center text-sm py-6" style="color: var(--gk-text-muted);">No activities defined yet.</td></tr>';
    return;
  }
  tbody.innerHTML = pdState.activities.map(a =>
    '<tr data-testid="pd-activity-row-' + escHtml(a.entity_id) + '">' +
      '<td><div class="font-medium">' + escHtml(a.name) + '</div><code class="text-xs">' + escHtml(a.entity_id) + '</code></td>' +
      '<td class="text-xs">' + escHtml((a.activity_dialogs || []).join(', ') || '-') + '</td>' +
      '<td class="text-xs">' + (a.sla && a.sla.deadline_minutes ? (a.sla.deadline_minutes + 'm') : '-') + '</td>' +
      '<td class="text-right whitespace-nowrap space-x-1">' +
        '<button type="button" onclick="pdEditActivity(\'' + escHtml(a.entity_id) + '\')" class="gk-btn-secondary text-xs py-1 px-2">Edit</button>' +
        '<button type="button" onclick="pdDeleteEntity(\'activities\', \'' + escHtml(a.entity_id) + '\')" class="gk-btn-danger-outline text-xs py-1 px-2">Delete</button>' +
      '</td>' +
    '</tr>'
  ).join('');
}

function pdNewActivity() {
  document.getElementById('pdActivityForm').reset();
  document.getElementById('pdActEntityID').value = '';
  document.querySelectorAll('#pdActDialogsBox input').forEach(cb => { cb.checked = false; });
  showBoxErr('activityFormError', null);
}

function pdEditActivity(entityID) {
  const a = pdState.activities.find(x => x.entity_id === entityID);
  if (!a) return;
  document.getElementById('pdActEntityID').value = a.entity_id;
  document.getElementById('pdActName').value = a.name;
  const set = new Set(a.activity_dialogs || []);
  document.querySelectorAll('#pdActDialogsBox input').forEach(cb => { cb.checked = set.has(cb.value); });
  document.getElementById('pdActSLADeadline').value = (a.sla && a.sla.deadline_minutes) || 0;
  document.getElementById('pdActSLANotify').value = (a.sla && a.sla.notify_percent) || 0;
  document.getElementById('pdActSLACalendar').value = (a.sla && a.sla.calendar) || '';
  document.getElementById('pdActSLAID').value = String((a.sla && a.sla.sla_id) || 0);
  showBoxErr('activityFormError', null);
}

async function pdSubmitActivity(event) {
  if (event) event.preventDefault();
  showBoxErr('activityFormError', null);
  const payload = {
    entity_id: document.getElementById('pdActEntityID').value.trim(),
    name: document.getElementById('pdActName').value.trim(),
    activity_dialogs: Array.from(document.querySelectorAll('#pdActDialogsBox input:checked')).map(cb => cb.value),
    sla: {
      deadline_minutes: parseInt(document.getElementById('pdActSLADeadline').value, 10) || 0,
      notify_percent: parseInt(document.getElementById('pdActSLANotify').value, 10) || 0,
      calendar: document.getElementById('pdActSLACalendar').value.trim(),
      sla_id: parseInt(document.getElementById('pdActSLAID').value, 10) || 0
    }
  };
  const resp = await fetch('/api/plugins/process-designer/activities', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
    credentials: 'same-origin',
    body: JSON.stringify(payload)
  });
  const data = await resp.json();
  if (!resp.ok || !data.success) {
    showBoxErr('activityFormError', data);
    return false;
  }
  showNotice('Saved activity ' + data.entity_id, false);
  await pdLoadOverview();
  pdNewActivity();
  return false;
}

function pdRenderDialogs() {
  const tbody = document.getElementById('pdDialogsBody');
  if (pdState.dialogs.length === 0) {
    tbody.innerHTML = '<tr><td colspan="4" class="text-center text-sm py-6" style="color: var(--gk-text-muted);">No activity dialogs defined yet.</td></tr>';
    return;
  }
  tbody.innerHTML = pdState.dialogs.map(d =>
    '<tr data-testid="pd-dialog-row-' + escHtml(d.entity_id) + '">' +
      '<td><div class="font-medium">' + escHtml(d.name) + '</div><code class="text-xs">' + escHtml(d.entity_id) + '</code></td>' +
      '<td class="text-xs">' + escHtml((d.interface || []).join(', ')) + '</td>' +
      '<td class="text-xs">' + (d.fields || []).length + '</td>' +
      '<td class="text-right whitespace-nowrap space-x-1">' +
        '<button type="button" onclick="pdEditDialog(\'' + escHtml(d.entity_id) + '\')" class="gk-btn-secondary text-xs py-1 px-2">Edit</button>' +
        '<button type="button" onclick="pdDeleteEntity(\'dialogs\', \'' + escHtml(d.entity_id) + '\')" class="gk-btn-danger-outline text-xs py-1 px-2">Delete</button>' +
      '</td>' +
    '</tr>'
  ).join('');
}

function pdNewDialog() {
  document.getElementById('pdDialogForm').reset();
  document.getElementById('pdDlgEntityID').value = '';
  document.getElementById('pdDlgFieldsBox').innerHTML = '';
  document.getElementById('pdDlgAgentIf').checked = true;
  showBoxErr('dialogFormError', null);
}

function pdEditDialog(entityID) {
  const d = pdState.dialogs.find(x => x.entity_id === entityID);
  if (!d) return;
  document.getElementById('pdDlgEntityID').value = d.entity_id;
  document.getElementById('pdDlgName').value = d.name;
  document.getElementById('pdDlgDescShort').value = d.description_short || '';
  document.getElementById('pdDlgSubmitText').value = d.submit_button_text || '';
  const ifSet = new Set(d.interface || []);
  document.getElementById('pdDlgAgentIf').checked = ifSet.has('AgentInterface');
  document.getElementById('pdDlgCustIf').checked = ifSet.has('CustomerInterface');
  const box = document.getElementById('pdDlgFieldsBox');
  box.innerHTML = '';
  (d.fields || []).forEach(f => pdAddDialogFieldRow(f));
  showBoxErr('dialogFormError', null);
}

function pdAddDialogFieldRow(field) {
  const box = document.getElementById('pdDlgFieldsBox');
  const div = document.createElement('div');
  div.className = 'grid grid-cols-12 gap-1.5 items-center pd-dlg-field-row';
  const suggestions = (pdState.options.dialog_fields_standard || ['Title', 'QueueID', 'PriorityID', 'StateID', 'Article']);
  div.innerHTML =
    '<input type="text" list="pdStdFieldsList" class="col-span-5 gk-input-neon text-xs pd-df-key" placeholder="Field key (e.g. Title)">' +
    '<select class="col-span-3 gk-select-neon text-xs pd-df-display">' +
      '<option value="2">Required (2)</option>' +
      '<option value="1">Optional (1)</option>' +
      '<option value="0">Hidden (0)</option>' +
    '</select>' +
    '<input type="text" class="col-span-3 gk-input-neon text-xs pd-df-default" placeholder="Default">' +
    '<button type="button" onclick="this.closest(\'.pd-dlg-field-row\').remove()" class="col-span-1 gk-btn-danger-outline text-xs py-1 px-1">x</button>' +
    '<datalist id="pdStdFieldsList">' + suggestions.map(s => '<option value="' + escHtml(s) + '">').join('') + '</datalist>';
  box.appendChild(div);
  if (field) {
    div.querySelector('.pd-df-key').value = field.key || '';
    div.querySelector('.pd-df-display').value = String(field.display != null ? field.display : 1);
    div.querySelector('.pd-df-default').value = field.default_value || '';
  }
}

async function pdSubmitDialog(event) {
  if (event) event.preventDefault();
  showBoxErr('dialogFormError', null);
  const ifaces = [];
  if (document.getElementById('pdDlgAgentIf').checked) ifaces.push('AgentInterface');
  if (document.getElementById('pdDlgCustIf').checked) ifaces.push('CustomerInterface');
  const fields = Array.from(document.querySelectorAll('#pdDlgFieldsBox .pd-dlg-field-row')).map(r => ({
    key: r.querySelector('.pd-df-key').value.trim(),
    display: parseInt(r.querySelector('.pd-df-display').value, 10),
    default_value: r.querySelector('.pd-df-default').value.trim()
  }));
  const payload = {
    entity_id: document.getElementById('pdDlgEntityID').value.trim(),
    name: document.getElementById('pdDlgName').value.trim(),
    description_short: document.getElementById('pdDlgDescShort').value.trim(),
    submit_button_text: document.getElementById('pdDlgSubmitText').value.trim(),
    interface: ifaces,
    fields: fields
  };
  const resp = await fetch('/api/plugins/process-designer/dialogs', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
    credentials: 'same-origin',
    body: JSON.stringify(payload)
  });
  const data = await resp.json();
  if (!resp.ok || !data.success) {
    showBoxErr('dialogFormError', data);
    return false;
  }
  showNotice('Saved activity dialog ' + data.entity_id, false);
  await pdLoadOverview();
  pdNewDialog();
  return false;
}

function pdRenderTransitions() {
  const tbody = document.getElementById('pdTransitionsBody');
  if (pdState.transitions.length === 0) {
    tbody.innerHTML = '<tr><td colspan="4" class="text-center text-sm py-6" style="color: var(--gk-text-muted);">No transitions defined yet.</td></tr>';
    return;
  }
  tbody.innerHTML = pdState.transitions.map(t =>
    '<tr data-testid="pd-transition-row-' + escHtml(t.entity_id) + '">' +
      '<td><div class="font-medium">' + escHtml(t.name) + '</div><code class="text-xs">' + escHtml(t.entity_id) + '</code></td>' +
      '<td class="text-xs uppercase">' + escHtml(t.condition_linking || 'and') + '</td>' +
      '<td class="text-xs">' + (t.conditions || []).length + ' group(s)</td>' +
      '<td class="text-right whitespace-nowrap space-x-1">' +
        '<button type="button" onclick="pdEditTransition(\'' + escHtml(t.entity_id) + '\')" class="gk-btn-secondary text-xs py-1 px-2">Edit</button>' +
        '<button type="button" onclick="pdDeleteEntity(\'transitions\', \'' + escHtml(t.entity_id) + '\')" class="gk-btn-danger-outline text-xs py-1 px-2">Delete</button>' +
      '</td>' +
    '</tr>'
  ).join('');
}

function pdNewTransition() {
  document.getElementById('pdTransitionForm').reset();
  document.getElementById('pdTrEntityID').value = '';
  document.getElementById('pdTrConditionsBox').innerHTML = '';
  showBoxErr('transitionFormError', null);
}

function pdEditTransition(entityID) {
  const t = pdState.transitions.find(x => x.entity_id === entityID);
  if (!t) return;
  document.getElementById('pdTrEntityID').value = t.entity_id;
  document.getElementById('pdTrName').value = t.name;
  document.getElementById('pdTrLinking').value = t.condition_linking || 'and';
  const box = document.getElementById('pdTrConditionsBox');
  box.innerHTML = '';
  (t.conditions || []).forEach(grp => {
    (grp.matchers || []).forEach(m => pdAddConditionRow(m));
  });
  showBoxErr('transitionFormError', null);
}

function pdAddConditionRow(matcher) {
  const box = document.getElementById('pdTrConditionsBox');
  const div = document.createElement('div');
  div.className = 'grid grid-cols-12 gap-1.5 items-center pd-cond-row';
  const mTypes = pdState.options.matcher_types || ['String', 'NotString', 'Regexp', 'Contains', 'NumericEQ'];
  div.innerHTML =
    '<input type="text" class="col-span-4 gk-input-neon text-xs pd-cond-field" placeholder="Field (e.g. PriorityID)">' +
    '<select class="col-span-3 gk-select-neon text-xs pd-cond-type">' + mTypes.map(mt => '<option value="' + escHtml(mt) + '">' + escHtml(mt) + '</option>').join('') + '</select>' +
    '<input type="text" class="col-span-4 gk-input-neon text-xs pd-cond-match" placeholder="Match value">' +
    '<button type="button" onclick="this.closest(\'.pd-cond-row\').remove()" class="col-span-1 gk-btn-danger-outline text-xs py-1 px-1">x</button>';
  box.appendChild(div);
  if (matcher) {
    div.querySelector('.pd-cond-field').value = matcher.field || '';
    div.querySelector('.pd-cond-type').value = matcher.type || 'String';
    div.querySelector('.pd-cond-match').value = matcher.match || '';
  }
}

async function pdSubmitTransition(event) {
  if (event) event.preventDefault();
  showBoxErr('transitionFormError', null);
  const rows = Array.from(document.querySelectorAll('#pdTrConditionsBox .pd-cond-row'));
  const conditions = [];
  if (rows.length > 0) {
    conditions.push({
      type: document.getElementById('pdTrLinking').value || 'and',
      matchers: rows.map(r => ({
        field: r.querySelector('.pd-cond-field').value.trim(),
        type: r.querySelector('.pd-cond-type').value,
        match: r.querySelector('.pd-cond-match').value
      }))
    });
  }
  const payload = {
    entity_id: document.getElementById('pdTrEntityID').value.trim(),
    name: document.getElementById('pdTrName').value.trim(),
    condition_linking: document.getElementById('pdTrLinking').value,
    conditions: conditions
  };
  const resp = await fetch('/api/plugins/process-designer/transitions', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
    credentials: 'same-origin',
    body: JSON.stringify(payload)
  });
  const data = await resp.json();
  if (!resp.ok || !data.success) {
    showBoxErr('transitionFormError', data);
    return false;
  }
  showNotice('Saved transition ' + data.entity_id, false);
  await pdLoadOverview();
  pdNewTransition();
  return false;
}

function pdRenderActions() {
  const tbody = document.getElementById('pdActionsBody');
  if (pdState.actions.length === 0) {
    tbody.innerHTML = '<tr><td colspan="4" class="text-center text-sm py-6" style="color: var(--gk-text-muted);">No transition actions defined yet.</td></tr>';
    return;
  }
  tbody.innerHTML = pdState.actions.map(ac =>
    '<tr data-testid="pd-action-row-' + escHtml(ac.entity_id) + '">' +
      '<td><div class="font-medium">' + escHtml(ac.name) + '</div><code class="text-xs">' + escHtml(ac.entity_id) + '</code></td>' +
      '<td><code class="text-xs">' + escHtml(ac.module) + '</code></td>' +
      '<td class="text-xs">' + (ac.params || []).length + '</td>' +
      '<td class="text-right whitespace-nowrap space-x-1">' +
        '<button type="button" onclick="pdEditAction(\'' + escHtml(ac.entity_id) + '\')" class="gk-btn-secondary text-xs py-1 px-2">Edit</button>' +
        '<button type="button" onclick="pdDeleteEntity(\'transition-actions\', \'' + escHtml(ac.entity_id) + '\')" class="gk-btn-danger-outline text-xs py-1 px-2">Delete</button>' +
      '</td>' +
    '</tr>'
  ).join('');
}

function pdNewAction() {
  document.getElementById('pdActionForm').reset();
  document.getElementById('pdActnEntityID').value = '';
  document.getElementById('pdActnParamsBox').innerHTML = '';
  showBoxErr('actionFormError', null);
}

function pdEditAction(entityID) {
  const ac = pdState.actions.find(x => x.entity_id === entityID);
  if (!ac) return;
  document.getElementById('pdActnEntityID').value = ac.entity_id;
  document.getElementById('pdActnName').value = ac.name;
  document.getElementById('pdActnModule').value = ac.module;
  const box = document.getElementById('pdActnParamsBox');
  box.innerHTML = '';
  (ac.params || []).forEach(p => pdAddActionParamRow(p));
  showBoxErr('actionFormError', null);
}

function pdAddActionParamRow(param) {
  const box = document.getElementById('pdActnParamsBox');
  const div = document.createElement('div');
  div.className = 'grid grid-cols-12 gap-1.5 items-center pd-param-row';
  div.innerHTML =
    '<input type="text" class="col-span-5 gk-input-neon text-xs pd-param-key" placeholder="Key (e.g. Title)">' +
    '<input type="text" class="col-span-6 gk-input-neon text-xs pd-param-val" placeholder="Value">' +
    '<button type="button" onclick="this.closest(\'.pd-param-row\').remove()" class="col-span-1 gk-btn-danger-outline text-xs py-1 px-1">x</button>';
  box.appendChild(div);
  if (param) {
    div.querySelector('.pd-param-key').value = param.key || '';
    div.querySelector('.pd-param-val').value = param.value || '';
  }
}

async function pdSubmitAction(event) {
  if (event) event.preventDefault();
  showBoxErr('actionFormError', null);
  const params = Array.from(document.querySelectorAll('#pdActnParamsBox .pd-param-row')).map(r => ({
    key: r.querySelector('.pd-param-key').value.trim(),
    value: r.querySelector('.pd-param-val').value
  }));
  const payload = {
    entity_id: document.getElementById('pdActnEntityID').value.trim(),
    name: document.getElementById('pdActnName').value.trim(),
    module: document.getElementById('pdActnModule').value,
    params: params
  };
  const resp = await fetch('/api/plugins/process-designer/transition-actions', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
    credentials: 'same-origin',
    body: JSON.stringify(payload)
  });
  const data = await resp.json();
  if (!resp.ok || !data.success) {
    showBoxErr('actionFormError', data);
    return false;
  }
  showNotice('Saved transition action ' + data.entity_id, false);
  await pdLoadOverview();
  pdNewAction();
  return false;
}

async function pdDeleteEntity(kind, entityID) {
  const resp = await fetch('/api/plugins/process-designer/' + kind + '/' + encodeURIComponent(entityID), {
    method: 'DELETE',
    headers: { 'Accept': 'application/json' },
    credentials: 'same-origin'
  });
  const data = await resp.json();
  if (!resp.ok || !data.success) {
    showNotice(data.error || 'Delete failed', true);
    return;
  }
  showNotice('Deleted ' + entityID, false);
  await pdLoadOverview();
}

const pdCanvas = {
  processId: '',
  processName: '',
  startActivity: '',
  nodes: [],
  edges: [],
  width: 900,
  height: 520,
  selected: null,
  pendingConnect: null,
  undoStack: [],
  redoStack: [],
  dirty: false,
  serverError: '',
  draggingPaletteActivity: '',
  nodeDrag: null,
  connectDrag: null,
  suppressClick: false
};

function pdSnap(v) {
  const snapEl = document.getElementById('pdSnapGrid');
  const val = (!snapEl || snapEl.checked) ? Math.round(v / 20) * 20 : Math.round(v);
  return Math.max(20, val);
}

function pdCloneNode(n) {
  return {
    entity_id: n.entity_id,
    name: n.name,
    x: Number(n.x) || 40,
    y: Number(n.y) || 40,
    width: Number(n.width) || 220,
    height: Number(n.height) || 88,
    is_start: Boolean(n.is_start),
    is_terminal: Boolean(n.is_terminal),
    reachable: n.reachable !== false,
    dialogs: (n.dialogs || []).map(d => ({ entity_id: d.entity_id, name: d.name })),
    sla_minutes: Number(n.sla_minutes) || 0
  };
}

function pdCloneEdge(e) {
  return {
    id: e.id || (e.source + '::' + e.transition_entity_id + '::' + e.target),
    source: e.source,
    target: e.target,
    transition_entity_id: e.transition_entity_id,
    transition_name: e.transition_name || e.transition_entity_id,
    has_conditions: Boolean(e.has_conditions),
    condition_linking: e.condition_linking || '',
    conditions: e.conditions || [],
    action_count: Number(e.action_count) || 0,
    actions: (e.actions || []).map(a => ({ entity_id: a.entity_id, name: a.name, module: a.module }))
  };
}

function pdSnapshotCanvas() {
  return {
    startActivity: pdCanvas.startActivity,
    nodes: pdCanvas.nodes.map(pdCloneNode),
    edges: pdCanvas.edges.map(pdCloneEdge)
  };
}

function pdRestoreSnapshot(snap) {
  if (!snap) return;
  pdCanvas.startActivity = snap.startActivity;
  pdCanvas.nodes = snap.nodes.map(pdCloneNode);
  pdCanvas.edges = snap.edges.map(pdCloneEdge);
  pdCanvas.pendingConnect = null;
  pdCanvas.dirty = true;
  pdCanvas.serverError = '';
  pdRecomputeGraphMeta();
  pdSyncCanvasControls();
  pdRenderPalette();
  pdRenderSVGDiagram();
  pdRenderInspector();
}

function pdPushUndo() {
  pdCanvas.undoStack.push(pdSnapshotCanvas());
  if (pdCanvas.undoStack.length > 40) {
    pdCanvas.undoStack.shift();
  }
  pdCanvas.redoStack = [];
  pdSyncCanvasControls();
}

function pdUndoCanvas() {
  if (pdCanvas.undoStack.length === 0) return;
  pdCanvas.redoStack.push(pdSnapshotCanvas());
  const prev = pdCanvas.undoStack.pop();
  pdRestoreSnapshot(prev);
}

function pdRedoCanvas() {
  if (pdCanvas.redoStack.length === 0) return;
  pdCanvas.undoStack.push(pdSnapshotCanvas());
  const nxt = pdCanvas.redoStack.pop();
  pdRestoreSnapshot(nxt);
}

function pdSyncCanvasControls() {
  const dirtyBadge = document.getElementById('pdDirtyBadge');
  const discardBtn = document.getElementById('pdDiscardCanvasBtn');
  const undoBtn = document.getElementById('pdUndoBtn');
  const redoBtn = document.getElementById('pdRedoBtn');
  if (dirtyBadge) dirtyBadge.classList.toggle('hidden', !pdCanvas.dirty);
  if (discardBtn) discardBtn.disabled = !pdCanvas.dirty;
  if (undoBtn) undoBtn.disabled = pdCanvas.undoStack.length === 0;
  if (redoBtn) redoBtn.disabled = pdCanvas.redoStack.length === 0;
}

function pdRecomputeGraphMeta() {
  const outgoing = {};
  const adj = {};
  pdCanvas.edges.forEach(e => {
    e.id = e.source + '::' + e.transition_entity_id + '::' + e.target;
    outgoing[e.source] = (outgoing[e.source] || 0) + 1;
    if (!adj[e.source]) adj[e.source] = [];
    adj[e.source].push(e.target);
  });

  const reachable = {};
  if (pdCanvas.startActivity) {
    const q = [pdCanvas.startActivity];
    reachable[pdCanvas.startActivity] = true;
    while (q.length > 0) {
      const cur = q.shift();
      (adj[cur] || []).forEach(nxt => {
        if (!reachable[nxt]) {
          reachable[nxt] = true;
          q.push(nxt);
        }
      });
    }
  }

  let hasTerminal = false;
  let maxR = 900;
  let maxB = 520;
  pdCanvas.nodes.forEach(n => {
    n.is_start = (n.entity_id === pdCanvas.startActivity);
    n.is_terminal = ((outgoing[n.entity_id] || 0) === 0);
    n.reachable = Boolean(reachable[n.entity_id]);
    if (n.is_terminal) hasTerminal = true;
    if (n.x + n.width + 140 > maxR) maxR = n.x + n.width + 140;
    if (n.y + n.height + 140 > maxB) maxB = n.y + n.height + 140;
  });
  pdCanvas.width = maxR;
  pdCanvas.height = maxB;

  const warnings = [];
  if (pdCanvas.nodes.length > 0) {
    pdCanvas.nodes.forEach(n => {
      if (!n.reachable) {
        warnings.push('Activity "' + n.name + '" (' + n.entity_id + ') is unreachable from StartActivity');
      }
    });
    if (!hasTerminal) {
      warnings.push('Process has no terminal activity (every activity has outgoing transitions)');
    }
  }
  pdCanvas.warnings = warnings;
}

function pdRenderPalette() {
  const list = document.getElementById('pdPaletteList');
  if (!list) return;
  if (pdState.activities.length === 0) {
    list.innerHTML = '<div class="text-xs py-3 text-center" style="color: var(--gk-text-muted);">No activities created yet.</div>';
    return;
  }
  const onCanvasSet = new Set(pdCanvas.nodes.map(n => n.entity_id));
  list.innerHTML = pdState.activities.map(a => {
    const onCanvas = onCanvasSet.has(a.entity_id);
    return (
      '<div class="p-2 rounded border flex items-center justify-between gap-1.5 cursor-grab pd-palette-item" draggable="true" data-activity-id="' + escHtml(a.entity_id) + '" data-testid="palette-activity-' + escHtml(a.entity_id) + '" style="border-color: var(--gk-border-subtle); background: var(--gk-bg-subtle);">' +
        '<div class="min-w-0 flex-1">' +
          '<div class="text-xs font-medium truncate" style="color: var(--gk-text-primary);">' + escHtml(a.name) + '</div>' +
          '<div class="text-[10px] truncate" style="color: var(--gk-text-muted);">' + escHtml(a.entity_id) + '</div>' +
          (onCanvas ? '<span class="inline-block mt-0.5 text-[10px] px-1.5 py-0 rounded" style="background: var(--gk-success-subtle); color: var(--gk-success);">On canvas</span>' : '') +
        '</div>' +
        '<button type="button" onclick="pdAddActivityToCanvas(\'' + escHtml(a.entity_id) + '\')" class="gk-btn-secondary text-xs px-1.5 py-0.5 shrink-0" data-testid="palette-add-' + escHtml(a.entity_id) + '" title="Add to canvas">+</button>' +
      '</div>'
    );
  }).join('');

  list.querySelectorAll('.pd-palette-item').forEach(el => {
    el.addEventListener('dragstart', ev => {
      const aid = el.getAttribute('data-activity-id');
      pdCanvas.draggingPaletteActivity = aid;
      if (ev.dataTransfer) {
        ev.dataTransfer.effectAllowed = 'copy';
        ev.dataTransfer.setData('application/x-goatflow-activity', aid);
        ev.dataTransfer.setData('text/plain', aid);
      }
    });
    el.addEventListener('dragend', () => {
      pdCanvas.draggingPaletteActivity = '';
    });
  });
}

function pdToggleQuickActivity(forceState) {
  const box = document.getElementById('pdPaletteQuickBox');
  if (!box) return;
  const shouldShow = (typeof forceState === 'boolean') ? forceState : box.classList.contains('hidden');
  box.classList.toggle('hidden', !shouldShow);
  if (shouldShow) {
    const inp = document.getElementById('pdPaletteQuickName');
    if (inp) {
      inp.value = '';
      inp.focus();
    }
  }
}

async function pdCreateQuickActivity() {
  const inp = document.getElementById('pdPaletteQuickName');
  const name = inp ? inp.value.trim() : '';
  if (!name) {
    showNotice('Activity name is required', true);
    return;
  }
  const resp = await fetch('/api/plugins/process-designer/activities', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
    credentials: 'same-origin',
    body: JSON.stringify({ name: name })
  });
  const data = await resp.json();
  if (!resp.ok || !data.success) {
    showNotice(data.error || 'Failed to create activity', true);
    return;
  }
  pdToggleQuickActivity(false);
  await pdLoadOverview(pdCanvas.processId);
  if (pdCanvas.processId) {
    pdAddActivityToCanvas(data.entity_id);
  }
  showNotice('Created activity ' + data.entity_id, false);
}

function pdBuildNodeFromCatalog(aid, x, y) {
  const act = pdState.activities.find(a => a.entity_id === aid);
  if (!act) return null;
  const dlgsByID = {};
  pdState.dialogs.forEach(d => { dlgsByID[d.entity_id] = d; });
  const dlgs = (act.activity_dialogs || []).map(did => ({
    entity_id: did,
    name: dlgsByID[did] ? dlgsByID[did].name : did
  }));
  return {
    entity_id: act.entity_id,
    name: act.name,
    x: pdSnap(x),
    y: pdSnap(y),
    width: 220,
    height: 88,
    is_start: act.entity_id === pdCanvas.startActivity,
    is_terminal: true,
    reachable: act.entity_id === pdCanvas.startActivity,
    dialogs: dlgs,
    sla_minutes: (act.sla && act.sla.deadline_minutes) ? Number(act.sla.deadline_minutes) : 0
  };
}

function pdAddActivityToCanvas(aid, dropX, dropY) {
  if (!pdCanvas.processId) {
    showNotice('Select a process first before adding activities to the canvas.', true);
    return;
  }
  const existing = pdCanvas.nodes.find(n => n.entity_id === aid);
  if (existing) {
    if (typeof dropX === 'number' && typeof dropY === 'number') {
      pdPushUndo();
      existing.x = pdSnap(dropX);
      existing.y = pdSnap(dropY);
      pdCanvas.dirty = true;
    }
    pdCanvas.selected = { kind: 'node', id: aid };
    pdCanvas.pendingConnect = null;
    pdRecomputeGraphMeta();
    pdSyncCanvasControls();
    pdRenderPalette();
    pdRenderSVGDiagram();
    pdRenderInspector();
    return;
  }
  let x = (typeof dropX === 'number') ? dropX : (80 + (pdCanvas.nodes.length % 4) * 260);
  let y = (typeof dropY === 'number') ? dropY : (80 + Math.floor(pdCanvas.nodes.length / 4) * 140);
  const created = pdBuildNodeFromCatalog(aid, x, y);
  if (!created) return;
  pdPushUndo();
  pdCanvas.nodes.push(created);
  pdCanvas.selected = { kind: 'node', id: aid };
  pdCanvas.pendingConnect = null;
  pdCanvas.dirty = true;
  pdCanvas.serverError = '';
  pdRecomputeGraphMeta();
  pdSyncCanvasControls();
  pdRenderPalette();
  pdRenderSVGDiagram();
  pdRenderInspector();
}

function pdAutoLayoutCanvas() {
  if (!pdCanvas.processId || pdCanvas.nodes.length === 0) return;
  pdPushUndo();
  const adj = {};
  pdCanvas.edges.forEach(e => {
    if (!adj[e.source]) adj[e.source] = [];
    adj[e.source].push(e.target);
  });
  const layer = {};
  const seen = {};
  if (pdCanvas.startActivity && pdCanvas.nodes.some(n => n.entity_id === pdCanvas.startActivity)) {
    const q = [pdCanvas.startActivity];
    seen[pdCanvas.startActivity] = true;
    layer[pdCanvas.startActivity] = 0;
    while (q.length > 0) {
      const cur = q.shift();
      (adj[cur] || []).forEach(nxt => {
        if (!seen[nxt]) {
          seen[nxt] = true;
          layer[nxt] = layer[cur] + 1;
          q.push(nxt);
        }
      });
    }
  }
  let maxL = 0;
  Object.values(layer).forEach(l => { if (l > maxL) maxL = l; });
  pdCanvas.nodes.forEach(n => {
    if (!seen[n.entity_id]) {
      maxL += 1;
      layer[n.entity_id] = maxL;
    }
  });
  const rowCount = {};
  pdCanvas.nodes.slice().sort((a, b) => {
    const d = (layer[a.entity_id] || 0) - (layer[b.entity_id] || 0);
    return d !== 0 ? d : a.entity_id.localeCompare(b.entity_id);
  }).forEach(n => {
    const l = layer[n.entity_id] || 0;
    const row = rowCount[l] || 0;
    rowCount[l] = row + 1;
    n.x = pdSnap(40 + l * 280);
    n.y = pdSnap(60 + row * 140);
  });
  pdCanvas.dirty = true;
  pdCanvas.serverError = '';
  pdRecomputeGraphMeta();
  pdSyncCanvasControls();
  pdRenderSVGDiagram();
  pdRenderInspector();
}

function pdOpenDiagram(entityID) {
  const sel = document.getElementById('pdDiagramProcessSelect');
  sel.value = entityID;
  pdSwitchTab('diagram');
}

function pdHandleDiagramProcessSelect(entityID) {
  if (pdCanvas.dirty && pdCanvas.processId && pdCanvas.processId !== entityID) {
    if (!window.confirm('Discard unsaved canvas changes for ' + pdCanvas.processId + '?')) {
      document.getElementById('pdDiagramProcessSelect').value = pdCanvas.processId;
      return;
    }
  }
  pdLoadDiagram(entityID);
}

function pdDiscardCanvas() {
  if (!pdCanvas.processId) return;
  pdLoadDiagram(pdCanvas.processId);
}

function pdZoomDiagram(factor) {
  pdState.diagramZoom = Math.max(0.4, Math.min(2.2, pdState.diagramZoom * factor));
  if (pdCanvas.processId) pdRenderSVGDiagram();
}

function pdResetZoom() {
  pdState.diagramZoom = 1;
  if (pdCanvas.processId) pdRenderSVGDiagram();
}

function pdApplyDiagramPayload(data) {
  pdState.lastDiagram = data;
  pdCanvas.processId = (data.process && data.process.entity_id) || '';
  pdCanvas.processName = (data.process && data.process.name) || pdCanvas.processId;
  pdCanvas.startActivity = (data.process && data.process.start_activity) || '';
  pdCanvas.nodes = (data.nodes || []).map(pdCloneNode);
  pdCanvas.edges = (data.edges || []).map(pdCloneEdge);
  pdCanvas.width = data.width || 900;
  pdCanvas.height = data.height || 520;
  pdCanvas.pendingConnect = null;
  pdCanvas.undoStack = [];
  pdCanvas.redoStack = [];
  pdCanvas.dirty = false;
  pdCanvas.serverError = '';
  if (pdCanvas.selected) {
    const stillExists = pdCanvas.selected.kind === 'node'
      ? pdCanvas.nodes.some(n => n.entity_id === pdCanvas.selected.id)
      : pdCanvas.edges.some(e => e.id === pdCanvas.selected.id);
    if (!stillExists) pdCanvas.selected = null;
  }
  pdRecomputeGraphMeta();
  pdSyncCanvasControls();
  pdRenderPalette();
  pdRenderSVGDiagram();
  pdRenderInspector();
}

async function pdLoadDiagram(entityID) {
  if (!entityID) return;
  const resp = await fetch('/api/plugins/process-designer/processes/' + encodeURIComponent(entityID) + '/diagram', {
    credentials: 'same-origin'
  });
  const data = await resp.json();
  if (!resp.ok || !data.success) {
    showNotice(data.error || 'Failed to render process diagram', true);
    return;
  }
  pdApplyDiagramPayload(data);
}

async function pdSaveCanvas() {
  if (!pdCanvas.processId) return;
  const layout = {};
  pdCanvas.nodes.forEach(n => {
    layout[n.entity_id] = { Left: Math.round(n.x), Top: Math.round(n.y) };
  });
  const paths = pdCanvas.edges.map(e => ({
    from_activity: e.source,
    transition_entity_id: e.transition_entity_id,
    to_activity: e.target,
    transition_actions: (e.actions || []).map(a => a.entity_id)
  }));
  const payload = {
    start_activity: pdCanvas.startActivity,
    paths: paths,
    layout: layout
  };
  const resp = await fetch('/api/plugins/process-designer/processes/' + encodeURIComponent(pdCanvas.processId) + '/canvas', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
    credentials: 'same-origin',
    body: JSON.stringify(payload)
  });
  const data = await resp.json();
  if (!resp.ok || !data.success) {
    let errMsg = data.error || 'Failed to save canvas';
    if (data.field_errors && typeof data.field_errors === 'object') {
      errMsg += ': ' + Object.entries(data.field_errors).map(([k, v]) => k + ': ' + v).join('; ');
    }
    pdCanvas.serverError = errMsg;
    pdRenderDiagramMessages();
    showNotice(data.error || 'Canvas validation failed', true);
    return;
  }
  const savedProcID = pdCanvas.processId;
  pdApplyDiagramPayload(data);
  showNotice('Saved visual canvas for ' + savedProcID, false);
  pdLoadOverview(savedProcID);
}

function pdClientToSvg(svg, clientX, clientY) {
  const rect = svg.getBoundingClientRect();
  const vbAttr = (svg.getAttribute('viewBox') || '0 0 900 520').split(/\s+/);
  const vbW = parseFloat(vbAttr[2]) || pdCanvas.width || 900;
  const vbH = parseFloat(vbAttr[3]) || pdCanvas.height || 520;
  const scaleX = rect.width > 0 ? (vbW / rect.width) : 1;
  const scaleY = rect.height > 0 ? (vbH / rect.height) : 1;
  return {
    x: (clientX - rect.left) * scaleX,
    y: (clientY - rect.top) * scaleY
  };
}

function pdFindNodeAtPoint(svgX, svgY, pad) {
  const p = typeof pad === 'number' ? pad : 0;
  for (let i = pdCanvas.nodes.length - 1; i >= 0; i--) {
    const n = pdCanvas.nodes[i];
    if (svgX >= n.x - p && svgX <= n.x + n.width + p && svgY >= n.y - p && svgY <= n.y + n.height + p) {
      return n;
    }
  }
  return null;
}

function pdRenderDiagramMessages() {
  const warnBox = document.getElementById('pdDiagramWarnings');
  if (!warnBox) return;
  if (pdCanvas.serverError) {
    warnBox.innerHTML = '<div>' + escHtml(pdCanvas.serverError) + '</div>';
    warnBox.style.background = 'rgba(var(--gk-error-rgb), 0.14)';
    warnBox.style.border = '1px solid var(--gk-error)';
    warnBox.style.color = 'var(--gk-error)';
    warnBox.classList.remove('hidden');
    return;
  }
  const warnings = pdCanvas.warnings || [];
  if (warnings.length > 0) {
    warnBox.innerHTML = warnings.map(w => '<div>' + escHtml(w) + '</div>').join('');
    warnBox.style.background = 'rgba(245, 158, 11, 0.14)';
    warnBox.style.border = '1px solid #f59e0b';
    warnBox.style.color = 'var(--gk-text-primary)';
    warnBox.classList.remove('hidden');
  } else {
    warnBox.classList.add('hidden');
  }
}

function pdComputeEdgeGeometry(src, dst, offset, selfLoop) {
  if (selfLoop) {
    const sx = src.x + src.width / 2;
    const sy = src.y;
    return {
      d: 'M ' + (sx - 20) + ' ' + sy + ' C ' + (sx - 44) + ' ' + (sy - 68) + ', ' + (sx + 44) + ' ' + (sy - 68) + ', ' + (sx + 20) + ' ' + sy,
      lx: sx,
      ly: sy - 56
    };
  }
  const sxC = src.x + src.width / 2;
  const syC = src.y + src.height / 2;
  const txC = dst.x + dst.width / 2;
  const tyC = dst.y + dst.height / 2;
  const dxC = txC - sxC;
  const dyC = tyC - syC;

  if (Math.abs(dyC) > Math.abs(dxC) * 1.15) {
    if (dyC >= 0) {
      const sx = sxC + offset;
      const sy = src.y + src.height;
      const tx = txC + offset;
      const ty = dst.y;
      const cp = Math.max(48, Math.abs(ty - sy) * 0.45);
      return {
        d: 'M ' + sx + ' ' + sy + ' C ' + sx + ' ' + (sy + cp) + ', ' + tx + ' ' + (ty - cp) + ', ' + tx + ' ' + ty,
        lx: (sx + tx) / 2 + offset * 0.4,
        ly: (sy + ty) / 2
      };
    }
    const sx = sxC + offset;
    const sy = src.y;
    const tx = txC + offset;
    const ty = dst.y + dst.height;
    const cp = Math.max(48, Math.abs(ty - sy) * 0.45);
    return {
      d: 'M ' + sx + ' ' + sy + ' C ' + sx + ' ' + (sy - cp) + ', ' + tx + ' ' + (ty + cp) + ', ' + tx + ' ' + ty,
      lx: (sx + tx) / 2 + offset * 0.4,
      ly: (sy + ty) / 2
    };
  }

  if (dxC >= -40) {
    const sx = src.x + src.width;
    const sy = syC + offset;
    const tx = dst.x;
    const ty = tyC + offset;
    const dx = Math.max(60, Math.abs(tx - sx) * 0.45);
    return {
      d: 'M ' + sx + ' ' + sy + ' C ' + (sx + dx) + ' ' + sy + ', ' + (tx - dx) + ' ' + ty + ', ' + tx + ' ' + ty,
      lx: (sx + tx) / 2,
      ly: (sy + ty) / 2 - 8 + offset * 0.4
    };
  }

  const sx = src.x;
  const sy = syC + offset;
  const tx = dst.x + dst.width;
  const ty = tyC + offset;
  const dx = Math.max(60, Math.abs(tx - sx) * 0.45);
  return {
    d: 'M ' + sx + ' ' + sy + ' C ' + (sx - dx) + ' ' + sy + ', ' + (tx + dx) + ' ' + ty + ', ' + tx + ' ' + ty,
    lx: (sx + tx) / 2,
    ly: (sy + ty) / 2 - 8 + offset * 0.4
  };
}

function pdRenderSVGDiagram() {
  pdRenderDiagramMessages();

  const svg = document.getElementById('processDiagramSVG');
  if (!svg) return;
  const w = pdCanvas.width || 900;
  const h = pdCanvas.height || 520;
  svg.setAttribute('viewBox', '0 0 ' + w + ' ' + h);
  svg.style.width = Math.round(w * pdState.diagramZoom) + 'px';
  svg.style.height = Math.round(h * pdState.diagramZoom) + 'px';

  const nodeMap = {};
  pdCanvas.nodes.forEach(n => { nodeMap[n.entity_id] = n; });

  const pairCounts = {};
  pdCanvas.edges.forEach(e => {
    const k = e.source < e.target ? (e.source + '|' + e.target) : (e.target + '|' + e.source);
    pairCounts[k] = (pairCounts[k] || 0) + 1;
  });

  let out =
    '<defs>' +
      '<pattern id="pdGrid" width="20" height="20" patternUnits="userSpaceOnUse">' +
        '<path d="M 20 0 L 0 0 0 20" fill="none" stroke="rgba(148, 163, 184, 0.14)" stroke-width="1"></path>' +
      '</pattern>' +
      '<marker id="pdArrow" markerWidth="10" markerHeight="7" refX="9" refY="3.5" orient="auto">' +
        '<polygon points="0 0, 10 3.5, 0 7" fill="var(--gk-primary)"></polygon>' +
      '</marker>' +
      '<marker id="pdArrowSel" markerWidth="10" markerHeight="7" refX="9" refY="3.5" orient="auto">' +
        '<polygon points="0 0, 10 3.5, 0 7" fill="#f59e0b"></polygon>' +
      '</marker>' +
    '</defs>' +
    '<rect id="pdCanvasBg" x="0" y="0" width="' + w + '" height="' + h + '" fill="url(#pdGrid)"></rect>';

  const pairSeen = {};
  pdCanvas.edges.forEach((e, idx) => {
    const src = nodeMap[e.source];
    const dst = nodeMap[e.target];
    if (!src || !dst) return;
    const k = e.source < e.target ? (e.source + '|' + e.target) : (e.target + '|' + e.source);
    const nth = pairSeen[k] || 0;
    pairSeen[k] = nth + 1;
    const offset = pairCounts[k] > 1 ? ((nth % 2 === 0 ? -1 : 1) * 26) : 0;
    const geom = pdComputeEdgeGeometry(src, dst, offset, e.source === e.target);
    const isSel = pdCanvas.selected && pdCanvas.selected.kind === 'edge' && pdCanvas.selected.id === e.id;
    const stroke = isSel ? '#f59e0b' : 'var(--gk-primary)';
    const marker = isSel ? 'url(#pdArrowSel)' : 'url(#pdArrow)';
    const label = e.transition_name + (e.has_conditions ? ' ?' : '') + (e.action_count > 0 ? (' [' + e.action_count + ']') : '');
    const pillW = Math.max(120, Math.min(220, label.length * 6.8 + 22));
    out +=
      '<g class="pd-diagram-edge cursor-pointer" data-testid="diagram-edge-' + escHtml(e.transition_entity_id) + '" data-edge-index="' + idx + '" data-edge-id="' + escHtml(e.id) + '">' +
        '<path d="' + geom.d + '" fill="none" stroke="transparent" stroke-width="14"></path>' +
        '<path d="' + geom.d + '" fill="none" stroke="' + stroke + '" stroke-width="' + (isSel ? '3' : '2') + '" marker-end="' + marker + '"></path>' +
        '<rect x="' + (geom.lx - pillW / 2) + '" y="' + (geom.ly - 11) + '" width="' + pillW + '" height="20" rx="6" fill="var(--gk-bg-elevated)" stroke="' + (isSel ? '#f59e0b' : 'var(--gk-border-subtle)') + '"></rect>' +
        '<text x="' + geom.lx + '" y="' + (geom.ly + 3) + '" text-anchor="middle" font-size="11" fill="var(--gk-text-primary)">' + escHtml(label) + '</text>' +
      '</g>';
  });

  pdCanvas.nodes.forEach((n, idx) => {
    const isSel = pdCanvas.selected && pdCanvas.selected.kind === 'node' && pdCanvas.selected.id === n.entity_id;
    const isHover = pdCanvas.connectDrag && pdCanvas.connectDrag.hoverTargetId === n.entity_id;
    const baseStroke = n.is_start ? 'var(--gk-primary)' : (n.is_terminal ? 'var(--gk-success)' : 'var(--gk-border-strong)');
    const stroke = isHover ? '#22d3ee' : (isSel ? '#f59e0b' : baseStroke);
    const strokeW = (isSel || isHover) ? '3' : '2';
    const roleTag = n.is_start ? 'START' : (n.is_terminal ? 'END' : 'STEP');
    const subInfo = ((n.dialogs || []).length) + ' dialog(s)' + (n.sla_minutes > 0 ? (' | SLA ' + n.sla_minutes + 'm') : '');
    const portX = n.x + n.width;
    const portY = n.y + n.height / 2;
    out +=
      '<g class="pd-diagram-node cursor-move" data-testid="diagram-node-' + escHtml(n.entity_id) + '" data-node-index="' + idx + '" data-entity-id="' + escHtml(n.entity_id) + '">' +
        '<rect class="pd-node-card" x="' + n.x + '" y="' + n.y + '" width="' + n.width + '" height="' + n.height + '" rx="10" fill="var(--gk-bg-elevated)" stroke="' + stroke + '" stroke-width="' + strokeW + '"></rect>' +
        '<text x="' + (n.x + 12) + '" y="' + (n.y + 22) + '" font-size="10" font-weight="700" fill="' + baseStroke + '">' + roleTag + '</text>' +
        '<text x="' + (n.x + 12) + '" y="' + (n.y + 44) + '" font-size="13" font-weight="600" fill="var(--gk-text-primary)">' + escHtml(n.name) + '</text>' +
        '<text x="' + (n.x + 12) + '" y="' + (n.y + 66) + '" font-size="11" fill="var(--gk-text-muted)">' + escHtml(subInfo) + '</text>' +
        '<circle class="pd-connect-handle cursor-crosshair" data-testid="diagram-connect-handle-' + escHtml(n.entity_id) + '" data-source-id="' + escHtml(n.entity_id) + '" cx="' + portX + '" cy="' + portY + '" r="7" fill="var(--gk-primary)" stroke="var(--gk-bg-elevated)" stroke-width="2"></circle>' +
      '</g>';
  });

  if (pdCanvas.connectDrag) {
    const src = nodeMap[pdCanvas.connectDrag.sourceId];
    if (src) {
      const sx = src.x + src.width;
      const sy = src.y + src.height / 2;
      out += '<path id="pdTempWire" d="M ' + sx + ' ' + sy + ' L ' + pdCanvas.connectDrag.x + ' ' + pdCanvas.connectDrag.y + '" fill="none" stroke="#22d3ee" stroke-width="2" stroke-dasharray="6 4" pointer-events="none"></path>';
    }
  }

  svg.innerHTML = out;

  svg.querySelectorAll('.pd-connect-handle').forEach(el => {
    el.addEventListener('mousedown', ev => {
      ev.preventDefault();
      ev.stopPropagation();
      const sourceId = el.getAttribute('data-source-id');
      const pt = pdClientToSvg(svg, ev.clientX, ev.clientY);
      pdCanvas.connectDrag = { sourceId: sourceId, x: pt.x, y: pt.y, hoverTargetId: null };
      pdRenderSVGDiagram();
    });
  });

  svg.querySelectorAll('.pd-diagram-node').forEach(el => {
    el.addEventListener('mousedown', ev => {
      if (ev.target && ev.target.classList && ev.target.classList.contains('pd-connect-handle')) return;
      ev.preventDefault();
      const entityId = el.getAttribute('data-entity-id');
      const n = pdCanvas.nodes.find(item => item.entity_id === entityId);
      if (!n) return;
      const pt = pdClientToSvg(svg, ev.clientX, ev.clientY);
      pdCanvas.nodeDrag = {
        entityId: entityId,
        startSvgX: pt.x,
        startSvgY: pt.y,
        origX: n.x,
        origY: n.y,
        moved: false,
        snapshotPushed: false
      };
    });
    el.addEventListener('click', ev => {
      ev.stopPropagation();
      if (pdCanvas.suppressClick) {
        pdCanvas.suppressClick = false;
        return;
      }
      const entityId = el.getAttribute('data-entity-id');
      pdCanvas.selected = { kind: 'node', id: entityId };
      pdCanvas.pendingConnect = null;
      pdRenderSVGDiagram();
      pdRenderInspector();
    });
  });

  svg.querySelectorAll('.pd-diagram-edge').forEach(el => {
    el.addEventListener('click', ev => {
      ev.stopPropagation();
      const edgeId = el.getAttribute('data-edge-id');
      pdCanvas.selected = { kind: 'edge', id: edgeId };
      pdCanvas.pendingConnect = null;
      pdRenderSVGDiagram();
      pdRenderInspector();
    });
  });

  const bg = document.getElementById('pdCanvasBg');
  if (bg) {
    bg.addEventListener('click', () => {
      pdCanvas.selected = null;
      pdCanvas.pendingConnect = null;
      pdRenderSVGDiagram();
      pdRenderInspector();
    });
  }
}

function pdRenderInspector() {
  const insp = document.getElementById('diagramInspector');
  if (!insp) return;

  if (pdCanvas.pendingConnect) {
    const pc = pdCanvas.pendingConnect;
    const src = pdCanvas.nodes.find(n => n.entity_id === pc.sourceId);
    const dst = pdCanvas.nodes.find(n => n.entity_id === pc.targetId);
    const trOpts = pdState.transitions.map(t => '<option value="' + escHtml(t.entity_id) + '">' + escHtml(t.name) + ' (' + escHtml(t.entity_id) + ')</option>').join('') +
      '<option value="__new__">-- Create New Transition --</option>';
    const actOpts = pdState.actions.map(a => '<option value="' + escHtml(a.entity_id) + '">' + escHtml(a.name) + ' (' + escHtml(a.module) + ')</option>').join('');
    insp.innerHTML =
      '<div data-testid="diagram-connect-panel" class="space-y-2.5">' +
        '<div class="font-semibold text-sm" style="color: var(--gk-text-primary);">Connect Transition</div>' +
        '<div>From: <strong>' + escHtml(src ? src.name : pc.sourceId) + '</strong> <code>(' + escHtml(pc.sourceId) + ')</code></div>' +
        '<div>To: <strong>' + escHtml(dst ? dst.name : pc.targetId) + '</strong> <code>(' + escHtml(pc.targetId) + ')</code></div>' +
        '<div id="pdConnError" data-testid="diagram-connect-error" class="hidden p-2 rounded text-xs"></div>' +
        '<div>' +
          '<label for="pdConnTransition" class="form-label">Transition</label>' +
          '<select id="pdConnTransition" data-testid="diagram-connect-transition" class="gk-select-neon text-xs w-full mt-1" onchange="pdToggleNewConnInput()">' + trOpts + '</select>' +
        '</div>' +
        '<div id="pdConnNewBox" class="' + (pdState.transitions.length === 0 ? '' : 'hidden') + '">' +
          '<label for="pdConnNewName" class="form-label">New Transition Name</label>' +
          '<input id="pdConnNewName" data-testid="diagram-connect-new-name" type="text" class="gk-input-neon text-xs w-full mt-1" placeholder="e.g. Approve Ticket">' +
        '</div>' +
        '<div>' +
          '<label for="pdConnActions" class="form-label">Transition Actions</label>' +
          '<select id="pdConnActions" data-testid="diagram-connect-actions" multiple class="gk-select-neon text-xs w-full mt-1" style="min-height: 60px;">' + actOpts + '</select>' +
        '</div>' +
        '<div class="flex justify-end gap-2 pt-1">' +
          '<button type="button" onclick="pdCancelConnect()" class="gk-btn-secondary text-xs py-1 px-2.5">Cancel</button>' +
          '<button type="button" onclick="pdConfirmConnect()" data-testid="diagram-connect-confirm" class="gk-btn-neon text-xs py-1 px-2.5">Connect</button>' +
        '</div>' +
      '</div>';
    if (pdState.transitions.length === 0) {
      const sel = document.getElementById('pdConnTransition');
      if (sel) sel.value = '__new__';
    }
    return;
  }

  if (pdCanvas.selected && pdCanvas.selected.kind === 'node') {
    const n = pdCanvas.nodes.find(item => item.entity_id === pdCanvas.selected.id);
    if (n) {
      const dlgs = (n.dialogs || []).map(d => '<li>' + escHtml(d.name) + ' <code>(' + escHtml(d.entity_id) + ')</code></li>').join('');
      const isStart = n.entity_id === pdCanvas.startActivity;
      insp.innerHTML =
        '<div class="font-semibold text-sm" style="color: var(--gk-text-primary);">' + escHtml(n.name) + '</div>' +
        '<div><code>' + escHtml(n.entity_id) + '</code></div>' +
        '<div>Role: ' + (n.is_start ? 'Start Activity' : (n.is_terminal ? 'Terminal Activity' : 'Intermediate Step')) + '</div>' +
        '<div>SLA Deadline: ' + (n.sla_minutes > 0 ? (n.sla_minutes + ' min') : 'None') + '</div>' +
        '<div>Dialogs:<ul class="list-disc pl-4 mt-1">' + (dlgs || '<li>None</li>') + '</ul></div>' +
        '<div class="grid grid-cols-2 gap-2 pt-2 border-t" style="border-color: var(--gk-border-subtle);">' +
          '<div><label class="form-label">X</label><input id="pdNodeXInput" data-testid="inspector-node-x" type="number" min="0" value="' + Math.round(n.x) + '" onchange="pdSetSelectedNodePos()" class="gk-input-neon text-xs w-full mt-0.5"></div>' +
          '<div><label class="form-label">Y</label><input id="pdNodeYInput" data-testid="inspector-node-y" type="number" min="0" value="' + Math.round(n.y) + '" onchange="pdSetSelectedNodePos()" class="gk-input-neon text-xs w-full mt-0.5"></div>' +
        '</div>' +
        '<div class="flex flex-col gap-1.5 pt-2">' +
          '<button type="button" onclick="pdStartConnectFromNode(\'' + escHtml(n.entity_id) + '\')" data-testid="inspector-connect-btn" class="gk-btn-secondary text-xs py-1 px-2 text-left">Connect Transition &rarr;</button>' +
          (isStart ? '' : '<button type="button" onclick="pdSetStartActivity(\'' + escHtml(n.entity_id) + '\')" data-testid="inspector-set-start-btn" class="gk-btn-secondary text-xs py-1 px-2 text-left">Set as Start Activity</button>') +
          '<button type="button" onclick="pdJumpEditActivity(\'' + escHtml(n.entity_id) + '\')" data-testid="inspector-edit-activity-btn" class="gk-btn-secondary text-xs py-1 px-2 text-left">Edit Activity Settings</button>' +
          '<button type="button" onclick="pdRemoveNodeFromCanvas(\'' + escHtml(n.entity_id) + '\')" data-testid="inspector-remove-node-btn" class="gk-btn-danger-outline text-xs py-1 px-2 text-left"' + (isStart ? ' disabled title="Change Start Activity before removing"' : '') + '>Remove from Canvas</button>' +
        '</div>';
      return;
    }
  }

  if (pdCanvas.selected && pdCanvas.selected.kind === 'edge') {
    const e = pdCanvas.edges.find(item => item.id === pdCanvas.selected.id);
    if (e) {
      const acts = (e.actions || []).map(a => '<li>' + escHtml(a.name) + ' <code>(' + escHtml(a.module) + ')</code></li>').join('');
      const trOpts = pdState.transitions.map(t => '<option value="' + escHtml(t.entity_id) + '"' + (t.entity_id === e.transition_entity_id ? ' selected' : '') + '>' + escHtml(t.name) + '</option>').join('');
      const targetOpts = pdCanvas.nodes.map(n => '<option value="' + escHtml(n.entity_id) + '"' + (n.entity_id === e.target ? ' selected' : '') + '>' + escHtml(n.name) + '</option>').join('');
      const chosenActions = new Set((e.actions || []).map(a => a.entity_id));
      const actionOpts = pdState.actions.map(a => '<option value="' + escHtml(a.entity_id) + '"' + (chosenActions.has(a.entity_id) ? ' selected' : '') + '>' + escHtml(a.name) + '</option>').join('');
      insp.innerHTML =
        '<div class="font-semibold text-sm" style="color: var(--gk-text-primary);">' + escHtml(e.transition_name) + '</div>' +
        '<div><code>' + escHtml(e.transition_entity_id) + '</code></div>' +
        '<div>Path: <code>' + escHtml(e.source) + '</code> &rarr; <code>' + escHtml(e.target) + '</code></div>' +
        '<div>Conditions: ' + (e.has_conditions ? ('Yes (' + escHtml(e.condition_linking) + ')') : 'Unconditional') + '</div>' +
        '<div>Actions:<ul class="list-disc pl-4 mt-1">' + (acts || '<li>None</li>') + '</ul></div>' +
        '<div id="pdEdgeInspectErr" class="hidden p-2 rounded text-xs"></div>' +
        '<div class="space-y-2 pt-2 border-t" style="border-color: var(--gk-border-subtle);">' +
          '<div><label class="form-label">Transition</label><select id="pdEdgeTransitionSel" data-testid="inspector-edge-transition" class="gk-select-neon text-xs w-full mt-0.5">' + trOpts + '</select></div>' +
          '<div><label class="form-label">Target Activity</label><select id="pdEdgeTargetSel" data-testid="inspector-edge-target" class="gk-select-neon text-xs w-full mt-0.5">' + targetOpts + '</select></div>' +
          '<div><label class="form-label">Actions</label><select id="pdEdgeActionsSel" data-testid="inspector-edge-actions" multiple class="gk-select-neon text-xs w-full mt-0.5" style="min-height: 54px;">' + actionOpts + '</select></div>' +
          '<div class="flex flex-col gap-1.5">' +
            '<button type="button" onclick="pdApplyEdgeChanges(\'' + escHtml(e.id) + '\')" data-testid="inspector-edge-apply-btn" class="gk-btn-neon text-xs py-1 px-2">Apply Edge Changes</button>' +
            '<button type="button" onclick="pdJumpEditTransition(\'' + escHtml(e.transition_entity_id) + '\')" class="gk-btn-secondary text-xs py-1 px-2">Edit Transition Conditions</button>' +
            '<button type="button" onclick="pdRemoveEdgeFromCanvas(\'' + escHtml(e.id) + '\')" data-testid="inspector-remove-edge-btn" class="gk-btn-danger-outline text-xs py-1 px-2">Remove Edge</button>' +
          '</div>' +
        '</div>';
      return;
    }
  }

  insp.innerHTML =
    (pdCanvas.processId
      ? ('<div class="font-semibold text-sm" style="color: var(--gk-text-primary);">' + escHtml(pdCanvas.processName) + '</div>' +
         '<div><code>' + escHtml(pdCanvas.processId) + '</code></div>' +
         '<div>Nodes: ' + pdCanvas.nodes.length + ' | Transitions: ' + pdCanvas.edges.length + '</div>')
      : '') +
    '<div class="pt-2 border-t space-y-1" style="border-color: var(--gk-border-subtle);">' +
      '<div>Select an activity node or transition edge to inspect or edit it.</div>' +
      '<div>Drag activities from the palette onto the canvas, drag nodes to reposition, or drag from the right circular port to wire transitions.</div>' +
    '</div>';
}

function pdToggleNewConnInput() {
  const sel = document.getElementById('pdConnTransition');
  const box = document.getElementById('pdConnNewBox');
  if (sel && box) {
    box.classList.toggle('hidden', sel.value !== '__new__');
  }
}

function pdStartConnectFromNode(sourceId) {
  const others = pdCanvas.nodes.filter(n => n.entity_id !== sourceId);
  const targetId = others.length > 0 ? others[0].entity_id : sourceId;
  pdCanvas.pendingConnect = { sourceId: sourceId, targetId: targetId };
  pdRenderInspector();
}

function pdCancelConnect() {
  pdCanvas.pendingConnect = null;
  pdRenderInspector();
}

async function pdConfirmConnect() {
  const pc = pdCanvas.pendingConnect;
  if (!pc) return;
  const errEl = document.getElementById('pdConnError');
  const showConnErr = msg => {
    if (!errEl) return;
    errEl.textContent = msg;
    errEl.style.background = 'rgba(var(--gk-error-rgb), 0.12)';
    errEl.style.border = '1px solid var(--gk-error)';
    errEl.style.color = 'var(--gk-error)';
    errEl.classList.remove('hidden');
  };

  let trId = document.getElementById('pdConnTransition').value;
  if (trId === '__new__') {
    const newName = (document.getElementById('pdConnNewName').value || '').trim();
    if (!newName) {
      showConnErr('Enter a name for the new transition');
      return;
    }
    const resp = await fetch('/api/plugins/process-designer/transitions', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
      credentials: 'same-origin',
      body: JSON.stringify({ name: newName, condition_linking: 'and', conditions: [] })
    });
    const created = await resp.json();
    if (!resp.ok || !created.success) {
      showConnErr(created.error || 'Failed to create transition');
      return;
    }
    trId = created.entity_id;
    await pdLoadOverview(pdCanvas.processId);
  }

  if (pdCanvas.edges.some(e => e.source === pc.sourceId && e.transition_entity_id === trId)) {
    showConnErr('Transition "' + trId + '" is already used on "' + pc.sourceId + '"');
    return;
  }

  const trObj = pdState.transitions.find(t => t.entity_id === trId) || { entity_id: trId, name: trId };
  const selectedActionIds = Array.from(document.getElementById('pdConnActions').selectedOptions).map(o => o.value);
  const actionObjs = selectedActionIds.map(aid => {
    const found = pdState.actions.find(a => a.entity_id === aid);
    return found ? { entity_id: found.entity_id, name: found.name, module: found.module } : { entity_id: aid, name: aid, module: '' };
  });

  pdPushUndo();
  const edgeId = pc.sourceId + '::' + trId + '::' + pc.targetId;
  pdCanvas.edges.push({
    id: edgeId,
    source: pc.sourceId,
    target: pc.targetId,
    transition_entity_id: trId,
    transition_name: trObj.name,
    has_conditions: Boolean(trObj.has_conditions),
    condition_linking: trObj.condition_linking || '',
    conditions: trObj.conditions || [],
    action_count: actionObjs.length,
    actions: actionObjs
  });
  pdCanvas.pendingConnect = null;
  pdCanvas.selected = { kind: 'edge', id: edgeId };
  pdCanvas.dirty = true;
  pdCanvas.serverError = '';
  pdRecomputeGraphMeta();
  pdSyncCanvasControls();
  pdRenderSVGDiagram();
  pdRenderInspector();
}

function pdSetSelectedNodePos() {
  if (!pdCanvas.selected || pdCanvas.selected.kind !== 'node') return;
  const n = pdCanvas.nodes.find(item => item.entity_id === pdCanvas.selected.id);
  if (!n) return;
  const nx = pdSnap(parseInt(document.getElementById('pdNodeXInput').value, 10) || 20);
  const ny = pdSnap(parseInt(document.getElementById('pdNodeYInput').value, 10) || 20);
  pdPushUndo();
  n.x = nx;
  n.y = ny;
  pdCanvas.dirty = true;
  pdRecomputeGraphMeta();
  pdSyncCanvasControls();
  pdRenderSVGDiagram();
}

function pdSetStartActivity(aid) {
  if (!pdCanvas.nodes.some(n => n.entity_id === aid)) return;
  pdPushUndo();
  pdCanvas.startActivity = aid;
  pdCanvas.dirty = true;
  pdCanvas.serverError = '';
  pdRecomputeGraphMeta();
  pdSyncCanvasControls();
  pdRenderSVGDiagram();
  pdRenderInspector();
}

function pdRemoveNodeFromCanvas(aid) {
  if (aid === pdCanvas.startActivity) return;
  pdPushUndo();
  pdCanvas.nodes = pdCanvas.nodes.filter(n => n.entity_id !== aid);
  pdCanvas.edges = pdCanvas.edges.filter(e => e.source !== aid && e.target !== aid);
  pdCanvas.selected = null;
  pdCanvas.pendingConnect = null;
  pdCanvas.dirty = true;
  pdCanvas.serverError = '';
  pdRecomputeGraphMeta();
  pdSyncCanvasControls();
  pdRenderPalette();
  pdRenderSVGDiagram();
  pdRenderInspector();
}

function pdApplyEdgeChanges(edgeId) {
  const e = pdCanvas.edges.find(item => item.id === edgeId);
  if (!e) return;
  const newTr = document.getElementById('pdEdgeTransitionSel').value;
  const newTarget = document.getElementById('pdEdgeTargetSel').value;
  if (newTr !== e.transition_entity_id && pdCanvas.edges.some(other => other.id !== edgeId && other.source === e.source && other.transition_entity_id === newTr)) {
    const errEl = document.getElementById('pdEdgeInspectErr');
    if (errEl) {
      errEl.textContent = 'Transition "' + newTr + '" already exists on "' + e.source + '"';
      errEl.style.background = 'rgba(var(--gk-error-rgb), 0.12)';
      errEl.style.border = '1px solid var(--gk-error)';
      errEl.style.color = 'var(--gk-error)';
      errEl.classList.remove('hidden');
    }
    return;
  }
  const trObj = pdState.transitions.find(t => t.entity_id === newTr) || { entity_id: newTr, name: newTr };
  const actIds = Array.from(document.getElementById('pdEdgeActionsSel').selectedOptions).map(o => o.value);
  const actionObjs = actIds.map(aid => {
    const found = pdState.actions.find(a => a.entity_id === aid);
    return found ? { entity_id: found.entity_id, name: found.name, module: found.module } : { entity_id: aid, name: aid, module: '' };
  });

  pdPushUndo();
  e.transition_entity_id = newTr;
  e.transition_name = trObj.name;
  e.has_conditions = Boolean(trObj.has_conditions);
  e.condition_linking = trObj.condition_linking || '';
  e.conditions = trObj.conditions || [];
  e.target = newTarget;
  e.actions = actionObjs;
  e.action_count = actionObjs.length;
  e.id = e.source + '::' + e.transition_entity_id + '::' + e.target;
  pdCanvas.selected = { kind: 'edge', id: e.id };
  pdCanvas.dirty = true;
  pdCanvas.serverError = '';
  pdRecomputeGraphMeta();
  pdSyncCanvasControls();
  pdRenderSVGDiagram();
  pdRenderInspector();
}

function pdRemoveEdgeFromCanvas(edgeId) {
  pdPushUndo();
  pdCanvas.edges = pdCanvas.edges.filter(e => e.id !== edgeId);
  pdCanvas.selected = null;
  pdCanvas.dirty = true;
  pdCanvas.serverError = '';
  pdRecomputeGraphMeta();
  pdSyncCanvasControls();
  pdRenderSVGDiagram();
  pdRenderInspector();
}

function pdJumpEditActivity(aid) {
  pdSwitchTab('activities');
  pdEditActivity(aid);
}

function pdJumpEditTransition(trID) {
  pdSwitchTab('transitions');
  pdEditTransition(trID);
}

function initCanvasListeners() {
  const svg = document.getElementById('processDiagramSVG');
  if (svg) {
    svg.addEventListener('dragover', ev => {
      ev.preventDefault();
      if (ev.dataTransfer) ev.dataTransfer.dropEffect = 'copy';
    });
    svg.addEventListener('drop', ev => {
      ev.preventDefault();
      let aid = '';
      if (ev.dataTransfer) {
        aid = ev.dataTransfer.getData('application/x-goatflow-activity') || ev.dataTransfer.getData('text/plain') || '';
      }
      if (!aid) aid = pdCanvas.draggingPaletteActivity || '';
      pdCanvas.draggingPaletteActivity = '';
      if (!aid) return;
      const pt = pdClientToSvg(svg, ev.clientX, ev.clientY);
      pdAddActivityToCanvas(aid, pt.x - 110, pt.y - 44);
    });
  }

  window.addEventListener('mousemove', ev => {
    if (!svg) return;
    if (pdCanvas.nodeDrag) {
      const d = pdCanvas.nodeDrag;
      const pt = pdClientToSvg(svg, ev.clientX, ev.clientY);
      const dx = pt.x - d.startSvgX;
      const dy = pt.y - d.startSvgY;
      if (!d.moved && (dx * dx + dy * dy) <= 16) return;
      if (!d.snapshotPushed) {
        pdPushUndo();
        d.snapshotPushed = true;
      }
      d.moved = true;
      const n = pdCanvas.nodes.find(item => item.entity_id === d.entityId);
      if (!n) return;
      n.x = pdSnap(d.origX + dx);
      n.y = pdSnap(d.origY + dy);
      pdCanvas.dirty = true;
      pdCanvas.serverError = '';
      pdRecomputeGraphMeta();
      pdSyncCanvasControls();
      pdRenderSVGDiagram();
      const xIn = document.getElementById('pdNodeXInput');
      const yIn = document.getElementById('pdNodeYInput');
      if (pdCanvas.selected && pdCanvas.selected.kind === 'node' && pdCanvas.selected.id === n.entity_id) {
        if (xIn) xIn.value = String(Math.round(n.x));
        if (yIn) yIn.value = String(Math.round(n.y));
      }
      return;
    }

    if (pdCanvas.connectDrag) {
      const pt = pdClientToSvg(svg, ev.clientX, ev.clientY);
      pdCanvas.connectDrag.x = pt.x;
      pdCanvas.connectDrag.y = pt.y;
      const targetNode = pdFindNodeAtPoint(pt.x, pt.y, 12);
      const nextHover = targetNode ? targetNode.entity_id : null;
      if (nextHover !== pdCanvas.connectDrag.hoverTargetId) {
        pdCanvas.connectDrag.hoverTargetId = nextHover;
        pdRenderSVGDiagram();
        return;
      }
      const wire = document.getElementById('pdTempWire');
      const src = pdCanvas.nodes.find(n => n.entity_id === pdCanvas.connectDrag.sourceId);
      if (wire && src) {
        const sx = src.x + src.width;
        const sy = src.y + src.height / 2;
        wire.setAttribute('d', 'M ' + sx + ' ' + sy + ' L ' + pt.x + ' ' + pt.y);
      }
    }
  });

  window.addEventListener('mouseup', ev => {
    if (pdCanvas.nodeDrag) {
      const d = pdCanvas.nodeDrag;
      pdCanvas.nodeDrag = null;
      if (d.moved) {
        pdCanvas.suppressClick = true;
        pdCanvas.selected = { kind: 'node', id: d.entityId };
        pdCanvas.pendingConnect = null;
        pdRenderSVGDiagram();
        pdRenderInspector();
      }
      return;
    }

    if (pdCanvas.connectDrag && svg) {
      const cd = pdCanvas.connectDrag;
      pdCanvas.connectDrag = null;
      const pt = pdClientToSvg(svg, ev.clientX, ev.clientY);
      const targetNode = pdFindNodeAtPoint(pt.x, pt.y, 12);
      if (targetNode) {
        pdCanvas.pendingConnect = { sourceId: cd.sourceId, targetId: targetNode.entity_id };
        pdRenderSVGDiagram();
        pdRenderInspector();
      } else {
        pdRenderSVGDiagram();
      }
    }
  });

  window.addEventListener('keydown', ev => {
    if (pdState.activeTab !== 'diagram') return;
    const tag = ev.target && ev.target.tagName ? ev.target.tagName.toLowerCase() : '';
    if (tag === 'input' || tag === 'textarea' || tag === 'select') return;
    if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === 'z') {
      ev.preventDefault();
      if (ev.shiftKey) pdRedoCanvas();
      else pdUndoCanvas();
    } else if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === 'y') {
      ev.preventDefault();
      pdRedoCanvas();
    }
  });
}

(async function initDesigner() {
  initCanvasListeners();
  const root = document.querySelector('[data-testid="process-designer-root"]');
  const initialProc = root ? root.getAttribute('data-initial-process') : '';
  const initialTab = root ? root.getAttribute('data-initial-tab') : '';
  await pdLoadOverview(initialProc);
  if (initialTab && document.getElementById('tab-' + initialTab)) {
    pdSwitchTab(initialTab);
  }
})();
</script>
`)

	return jsonString(map[string]any{
		"html":        b.String(),
		"title":       "Process Designer",
		"active_page": "admin",
	})
}
