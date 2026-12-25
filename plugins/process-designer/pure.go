package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var validEntityIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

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

// normalizeEntityIDWith validates a caller-supplied entity ID, falling
// back to gen(prefix) when empty and recording problems in fieldErrs.
func normalizeEntityIDWith(raw, prefix string, fieldErrs map[string]string, gen func(string) string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return gen(prefix)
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

type entityExistsFunc func(table, entityID string) (bool, error)

// validateAndBuildPathsWith validates process paths against the given
// existence checker and builds the canonical path map. The DB-backed
// wrapper passes entityExists.
func validateAndBuildPathsWith(rawPaths []any, fieldErrs map[string]string, exists entityExistsFunc) (map[string]any, map[string]bool, string) {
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
		} else if exists2, qErr := exists("pm_activity", fromAct); qErr != nil {
			return nil, nil, qErr.Error()
		} else if !exists2 {
			fieldErrs[prefix+".from_activity"] = fmt.Sprintf("Activity %q does not exist", fromAct)
		}
		if trID == "" {
			fieldErrs[prefix+".transition_entity_id"] = "Transition is required"
		} else if exists2, qErr := exists("pm_transition", trID); qErr != nil {
			return nil, nil, qErr.Error()
		} else if !exists2 {
			fieldErrs[prefix+".transition_entity_id"] = fmt.Sprintf("Transition %q does not exist", trID)
		}
		if toAct == "" {
			fieldErrs[prefix+".to_activity"] = "Target activity is required"
		} else if exists2, qErr := exists("pm_activity", toAct); qErr != nil {
			return nil, nil, qErr.Error()
		} else if !exists2 {
			fieldErrs[prefix+".to_activity"] = fmt.Sprintf("Activity %q does not exist", toAct)
		}
		for _, aid := range actions {
			if exists2, qErr := exists("pm_transition_action", aid); qErr != nil {
				return nil, nil, qErr.Error()
			} else if !exists2 {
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

// parseAndValidateLayoutWith validates a canvas layout against the given
// existence checker and normalises coordinates to Left/Top ints.
func parseAndValidateLayoutWith(rawLayout any, fieldErrs map[string]string, exists entityExistsFunc) (map[string]any, bool, string) {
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
		exists2, qErr := exists("pm_activity", aid)
		if qErr != nil {
			return nil, true, qErr.Error()
		}
		if !exists2 {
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
