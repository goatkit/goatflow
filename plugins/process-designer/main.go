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

const pluginVersion = "1.0.0"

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
  "description": "Process designer forms with server-side validation and read-only SVG workflow diagrams for OTRS pm_* definitions",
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
	_ = json.Unmarshal(resp, &out)
	return out.Affected, nil
}

func hostNow() time.Time {
	resp, err := callHost("time_now", map[string]any{})
	if err == nil {
		var out struct {
			UnixNano int64  `json:"unix_nano"`
			RFC3339  string `json:"rfc3339"`
		}
		if json.Unmarshal(resp, &out) == nil {
			if out.RFC3339 != "" {
				if parsed, pErr := time.Parse(time.RFC3339, out.RFC3339); pErr == nil {
					return parsed.UTC()
				}
			}
			if out.UnixNano > 0 {
				return time.Unix(0, out.UnixNano).UTC()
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
		uid = 1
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

	// Validate and construct Path map.
	pathMap := map[string]any{}
	seenEdges := map[string]bool{}
	rawPaths, _ := args["paths"].([]any)
	involvedActs := map[string]bool{}
	if startAct != "" {
		involvedActs[startAct] = true
	}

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
			return errJSON(500, qErr.Error())
		} else if !exists {
			fieldErrs[prefix+".from_activity"] = fmt.Sprintf("Activity %q does not exist", fromAct)
		}
		if trID == "" {
			fieldErrs[prefix+".transition_entity_id"] = "Transition is required"
		} else if exists, qErr := entityExists("pm_transition", trID); qErr != nil {
			return errJSON(500, qErr.Error())
		} else if !exists {
			fieldErrs[prefix+".transition_entity_id"] = fmt.Sprintf("Transition %q does not exist", trID)
		}
		if toAct == "" {
			fieldErrs[prefix+".to_activity"] = "Target activity is required"
		} else if exists, qErr := entityExists("pm_activity", toAct); qErr != nil {
			return errJSON(500, qErr.Error())
		} else if !exists {
			fieldErrs[prefix+".to_activity"] = fmt.Sprintf("Activity %q does not exist", toAct)
		}
		for _, aid := range actions {
			if exists, qErr := entityExists("pm_transition_action", aid); qErr != nil {
				return errJSON(500, qErr.Error())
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

	// Preserve existing layout coordinates when present.
	rows, err := dbQuery(`SELECT id, layout FROM pm_process WHERE entity_id = ?`, entityID)
	if err != nil {
		return errJSON(500, "Failed to check existing process: "+err.Error())
	}
	layoutMap := map[string]any{}
	if len(rows) > 0 {
		layoutMap = decodeConfigMap(asString(rows[0]["layout"]))
	}
	// Seed default coordinates for activities missing layout entries.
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

	// Compute coordinates from stored layout when distinct and non-overlapping, otherwise layered grid.
	rowInLayer := map[int]int{}
	useStoredLayout := len(layoutMap) >= len(actIDs) && len(actIDs) > 0
	if useStoredLayout {
		seenCoord := map[string]bool{}
		for _, aid := range actIDs {
			pos := asMap(layoutMap[aid])
			lx, ly := asInt(pos["Left"]), asInt(pos["Top"])
			if lx == 0 && ly == 0 {
				useStoredLayout = false
				break
			}
			key := fmt.Sprintf("%d:%d", lx, ly)
			if seenCoord[key] {
				useStoredLayout = false
				break
			}
			seenCoord[key] = true
		}
	}

	nodes := make([]map[string]any, 0, len(actIDs))
	warnings := []string{}
	minX, minY := 1000000, 1000000
	hasTerminal := false

	type rawPos struct {
		x int
		y int
	}
	rawPositions := make(map[string]rawPos, len(actIDs))
	for _, aid := range actIDs {
		var x, y int
		if useStoredLayout {
			pos := asMap(layoutMap[aid])
			x = asInt(pos["Left"])
			y = asInt(pos["Top"])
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
		if minX < 30 {
			offsetX = 40 - minX
		}
		if minY < 30 {
			offsetY = 40 - minY
		}
	}

	maxX, maxY := 600, 320
	for _, aid := range actIDs {
		p := rawPositions[aid]
		x := p.x + offsetX
		y := p.y + offsetY
		if x+nodeW+60 > maxX {
			maxX = x + nodeW + 60
		}
		if y+nodeH+60 > maxY {
			maxY = y + nodeH + 60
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
	var b strings.Builder
	b.WriteString(`<div class="container mx-auto px-4 py-8 min-h-screen" data-testid="process-designer-root" data-initial-process="`)
	b.WriteString(html.EscapeString(requestedProc))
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
    <button type="button" data-tab="diagram" data-testid="designer-tab-diagram" class="pd-tab-btn gk-btn-secondary text-sm">Diagram (Read-Only)</button>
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

  <!-- Tab: Read-Only Diagram -->
  <section id="tab-diagram" class="pd-tab-panel hidden space-y-4">
    <div class="gk-card-glow p-4 flex flex-wrap items-center justify-between gap-3">
      <div class="flex items-center gap-3">
        <label for="pdDiagramProcessSelect" class="form-label mb-0">Process:</label>
        <select id="pdDiagramProcessSelect" data-testid="diagram-process-select" class="gk-select-neon text-sm w-64" onchange="pdLoadDiagram(this.value)"></select>
        <span class="gk-badge-accent text-xs px-2.5 py-1 rounded" data-testid="diagram-readonly-badge">Read-Only Diagram</span>
      </div>
      <div class="flex items-center gap-2">
        <button type="button" onclick="pdZoomDiagram(0.85)" class="gk-btn-secondary text-xs py-1 px-2.5" data-testid="diagram-zoom-out">-</button>
        <button type="button" onclick="pdResetZoom()" class="gk-btn-secondary text-xs py-1 px-2.5" data-testid="diagram-zoom-reset">100%</button>
        <button type="button" onclick="pdZoomDiagram(1.18)" class="gk-btn-secondary text-xs py-1 px-2.5" data-testid="diagram-zoom-in">+</button>
      </div>
    </div>
    <div id="pdDiagramWarnings" class="hidden p-3 rounded text-xs"></div>
    <div class="grid grid-cols-1 lg:grid-cols-4 gap-4">
      <div class="lg:col-span-3 gk-card-glow p-3 overflow-auto" style="min-height: 440px;">
        <svg id="processDiagramSVG" data-testid="process-diagram-svg" class="w-full" style="min-height: 420px; background: var(--gk-bg-subtle); border-radius: 0.5rem;"></svg>
      </div>
      <div class="gk-card-glow p-4">
        <h3 class="text-sm font-semibold mb-2 uppercase tracking-wider" style="color: var(--gk-text-muted);">Inspector</h3>
        <div id="diagramInspector" data-testid="diagram-inspector" class="text-xs space-y-2" style="color: var(--gk-text-secondary);">
          Select an activity node or transition edge on the diagram to inspect its configuration.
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
    if (sel && sel.value) pdLoadDiagram(sel.value);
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

function pdOpenDiagram(entityID) {
  const sel = document.getElementById('pdDiagramProcessSelect');
  sel.value = entityID;
  pdSwitchTab('diagram');
}

function pdZoomDiagram(factor) {
  pdState.diagramZoom = Math.max(0.4, Math.min(2.2, pdState.diagramZoom * factor));
  if (pdState.lastDiagram) pdRenderSVGDiagram(pdState.lastDiagram);
}

function pdResetZoom() {
  pdState.diagramZoom = 1;
  if (pdState.lastDiagram) pdRenderSVGDiagram(pdState.lastDiagram);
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
  pdState.lastDiagram = data;
  pdRenderSVGDiagram(data);
}

function pdRenderSVGDiagram(data) {
  const warnBox = document.getElementById('pdDiagramWarnings');
  const warnings = data.warnings || [];
  if (warnings.length > 0) {
    warnBox.innerHTML = warnings.map(w => '<div>' + escHtml(w) + '</div>').join('');
    warnBox.style.background = 'rgba(245, 158, 11, 0.14)';
    warnBox.style.border = '1px solid #f59e0b';
    warnBox.style.color = 'var(--gk-text-primary)';
    warnBox.classList.remove('hidden');
  } else {
    warnBox.classList.add('hidden');
  }

  const svg = document.getElementById('processDiagramSVG');
  const w = data.width || 800;
  const h = data.height || 420;
  svg.setAttribute('viewBox', '0 0 ' + w + ' ' + h);
  svg.style.width = Math.round(w * pdState.diagramZoom) + 'px';
  svg.style.height = Math.round(h * pdState.diagramZoom) + 'px';

  const nodeMap = {};
  (data.nodes || []).forEach(n => { nodeMap[n.entity_id] = n; });

  const pairCounts = {};
  (data.edges || []).forEach(e => {
    const k = e.source < e.target ? (e.source + '|' + e.target) : (e.target + '|' + e.source);
    pairCounts[k] = (pairCounts[k] || 0) + 1;
  });

  let out =
    '<defs>' +
      '<marker id="pdArrow" markerWidth="10" markerHeight="7" refX="9" refY="3.5" orient="auto">' +
        '<polygon points="0 0, 10 3.5, 0 7" fill="var(--gk-primary)"></polygon>' +
      '</marker>' +
    '</defs>';

  const pairSeen = {};
  (data.edges || []).forEach((e, idx) => {
    const src = nodeMap[e.source];
    const dst = nodeMap[e.target];
    if (!src || !dst) return;
    let dAttr = '';
    let lx = 0, ly = 0;
    if (e.source === e.target) {
      const sx = src.x + src.width / 2;
      const sy = src.y;
      dAttr = 'M ' + (sx - 20) + ' ' + sy + ' C ' + (sx - 40) + ' ' + (sy - 65) + ', ' + (sx + 40) + ' ' + (sy - 65) + ', ' + (sx + 20) + ' ' + sy;
      lx = sx;
      ly = sy - 54;
    } else {
      const k = e.source < e.target ? (e.source + '|' + e.target) : (e.target + '|' + e.source);
      const nth = pairSeen[k] || 0;
      pairSeen[k] = nth + 1;
      const offset = pairCounts[k] > 1 ? ((nth % 2 === 0 ? -1 : 1) * 26) : 0;
      const sx = src.x + src.width;
      const sy = src.y + src.height / 2 + offset;
      const tx = dst.x;
      const ty = dst.y + dst.height / 2 + offset;
      const dx = Math.max(60, Math.abs(tx - sx) * 0.45);
      dAttr = 'M ' + sx + ' ' + sy + ' C ' + (sx + dx) + ' ' + sy + ', ' + (tx - dx) + ' ' + ty + ', ' + tx + ' ' + ty;
      lx = (sx + tx) / 2;
      ly = (sy + ty) / 2 - 8 + offset * 0.4;
    }
    const label = e.transition_name + (e.has_conditions ? ' ?' : '') + (e.action_count > 0 ? (' [' + e.action_count + ']') : '');
    out +=
      '<g class="pd-diagram-edge cursor-pointer" data-testid="diagram-edge-' + escHtml(e.transition_entity_id) + '" data-edge-index="' + idx + '">' +
        '<path d="' + dAttr + '" fill="none" stroke="var(--gk-primary)" stroke-width="2" marker-end="url(#pdArrow)"></path>' +
        '<rect x="' + (lx - 72) + '" y="' + (ly - 11) + '" width="144" height="20" rx="6" fill="var(--gk-bg-elevated)" stroke="var(--gk-border-subtle)"></rect>' +
        '<text x="' + lx + '" y="' + (ly + 3) + '" text-anchor="middle" font-size="11" fill="var(--gk-text-primary)">' + escHtml(label) + '</text>' +
      '</g>';
  });

  (data.nodes || []).forEach((n, idx) => {
    const stroke = n.is_start ? 'var(--gk-primary)' : (n.is_terminal ? 'var(--gk-success)' : 'var(--gk-border-strong)');
    const roleTag = n.is_start ? 'START' : (n.is_terminal ? 'END' : 'STEP');
    const subInfo = ((n.dialogs || []).length) + ' dialog(s)' + (n.sla_minutes > 0 ? (' | SLA ' + n.sla_minutes + 'm') : '');
    out +=
      '<g class="pd-diagram-node cursor-pointer" data-testid="diagram-node-' + escHtml(n.entity_id) + '" data-node-index="' + idx + '">' +
        '<rect x="' + n.x + '" y="' + n.y + '" width="' + n.width + '" height="' + n.height + '" rx="10" fill="var(--gk-bg-elevated)" stroke="' + stroke + '" stroke-width="2"></rect>' +
        '<text x="' + (n.x + 12) + '" y="' + (n.y + 22) + '" font-size="10" font-weight="700" fill="' + stroke + '">' + roleTag + '</text>' +
        '<text x="' + (n.x + 12) + '" y="' + (n.y + 44) + '" font-size="13" font-weight="600" fill="var(--gk-text-primary)">' + escHtml(n.name) + '</text>' +
        '<text x="' + (n.x + 12) + '" y="' + (n.y + 66) + '" font-size="11" fill="var(--gk-text-muted)">' + escHtml(subInfo) + '</text>' +
      '</g>';
  });

  svg.innerHTML = out;
  svg.querySelectorAll('.pd-diagram-node').forEach(el => {
    el.addEventListener('click', () => {
      const n = data.nodes[parseInt(el.getAttribute('data-node-index'), 10)];
      if (!n) return;
      const dlgs = (n.dialogs || []).map(d => '<li>' + escHtml(d.name) + ' <code>(' + escHtml(d.entity_id) + ')</code></li>').join('');
      document.getElementById('diagramInspector').innerHTML =
        '<div class="font-semibold text-sm" style="color: var(--gk-text-primary);">' + escHtml(n.name) + '</div>' +
        '<div><code>' + escHtml(n.entity_id) + '</code></div>' +
        '<div>Role: ' + (n.is_start ? 'Start Activity' : (n.is_terminal ? 'Terminal Activity' : 'Intermediate Step')) + '</div>' +
        '<div>SLA Deadline: ' + (n.sla_minutes > 0 ? (n.sla_minutes + ' min') : 'None') + '</div>' +
        '<div>Dialogs:<ul class="list-disc pl-4 mt-1">' + (dlgs || '<li>None</li>') + '</ul></div>';
    });
  });
  svg.querySelectorAll('.pd-diagram-edge').forEach(el => {
    el.addEventListener('click', () => {
      const e = data.edges[parseInt(el.getAttribute('data-edge-index'), 10)];
      if (!e) return;
      const acts = (e.actions || []).map(a => '<li>' + escHtml(a.name) + ' <code>(' + escHtml(a.module) + ')</code></li>').join('');
      document.getElementById('diagramInspector').innerHTML =
        '<div class="font-semibold text-sm" style="color: var(--gk-text-primary);">' + escHtml(e.transition_name) + '</div>' +
        '<div><code>' + escHtml(e.transition_entity_id) + '</code></div>' +
        '<div>Path: <code>' + escHtml(e.source) + '</code> &rarr; <code>' + escHtml(e.target) + '</code></div>' +
        '<div>Conditions: ' + (e.has_conditions ? ('Yes (' + escHtml(e.condition_linking) + ')') : 'Unconditional') + '</div>' +
        '<div>Actions:<ul class="list-disc pl-4 mt-1">' + (acts || '<li>None</li>') + '</ul></div>';
    });
  });
}

(function initDesigner() {
  const root = document.querySelector('[data-testid="process-designer-root"]');
  const initialProc = root ? root.getAttribute('data-initial-process') : '';
  pdLoadOverview(initialProc);
})();
</script>
`)

	return jsonString(map[string]any{
		"html":        b.String(),
		"title":       "Process Designer",
		"active_page": "admin",
	})
}
