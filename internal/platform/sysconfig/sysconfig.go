package sysconfig

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Manager handles system configuration loading and deployment.
type Manager struct {
	db       *sql.DB
	settings map[string]*Setting
	// overrides holds values written by Set, so Get can serve them from
	// the cache without re-querying the modified-values table.
	overrides map[string]string
	mutex     sync.RWMutex
	// writeMu serializes the DB-write + cache-refresh pair in Set so two
	// concurrent Sets cannot invert cache and DB (a slower Set refreshing
	// the cache after a faster Set already wrote the DB).
	writeMu  sync.Mutex
	deployed bool
}

// Setting represents a configuration setting.
type Setting struct {
	ID                       int       `json:"id"`
	Name                     string    `json:"name"`
	Description              string    `json:"description"`
	Navigation               string    `json:"navigation"`
	IsInvisible              bool      `json:"is_invisible"`
	IsReadonly               bool      `json:"is_readonly"`
	IsRequired               bool      `json:"is_required"`
	IsValid                  bool      `json:"is_valid"`
	HasConfigLevel           int       `json:"has_configlevel"`
	UserModificationPossible bool      `json:"user_modification_possible"`
	UserModificationActive   bool      `json:"user_modification_active"`
	XMLContentRaw            string    `json:"xml_content_raw"`
	XMLContentParsed         string    `json:"xml_content_parsed"`
	XMLFilename              string    `json:"xml_filename"`
	EffectiveValue           string    `json:"effective_value"`
	CreateTime               time.Time `json:"create_time"`
	ChangeTime               time.Time `json:"change_time"`
	CreateBy                 int       `json:"create_by"`
	ChangeBy                 int       `json:"change_by"`

	// Parsed configuration data
	Type         string      `json:"type"`
	Default      interface{} `json:"default"`
	Options      []Option    `json:"options,omitempty"`
	Min          *int        `json:"min,omitempty"`
	Max          *int        `json:"max,omitempty"`
	Validation   string      `json:"validation,omitempty"`
	DependsOn    string      `json:"depends_on,omitempty"`
	DependsValue string      `json:"depends_value,omitempty"`
}

// Option represents a select option.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// DeployedConfig represents the deployed configuration file structure.
type DeployedConfig struct {
	Version   string                 `yaml:"version"`
	Timestamp time.Time              `yaml:"timestamp"`
	Settings  map[string]interface{} `yaml:"settings"`
	Metadata  map[string]interface{} `yaml:"metadata"`
}

// NewManager creates a new configuration manager.
func NewManager(db *sql.DB) *Manager {
	return &Manager{
		db:        db,
		settings:  make(map[string]*Setting),
		overrides: make(map[string]string),
	}
}

// Load loads all configuration settings from the database.
func (m *Manager) Load() error {
	m.mutex.Lock()
	defer m.mutex.Unlock()

	query := `
		SELECT 
			id, name, description, navigation, is_invisible, is_readonly, 
			is_required, is_valid, has_configlevel, user_modification_possible,
			user_modification_active, xml_content_raw, xml_content_parsed,
			xml_filename, effective_value, create_time, change_time,
			create_by, change_by
		FROM sysconfig_default 
		WHERE is_valid = 1
		ORDER BY navigation, name
	`

	rows, err := m.db.Query(database.ConvertPlaceholders(query))
	if err != nil {
		return fmt.Errorf("failed to query sysconfig_default: %w", err)
	}
	defer rows.Close()

	settings := make(map[string]*Setting)

	for rows.Next() {
		setting := &Setting{}
		err := rows.Scan(
			&setting.ID, &setting.Name, &setting.Description, &setting.Navigation,
			&setting.IsInvisible, &setting.IsReadonly, &setting.IsRequired,
			&setting.IsValid, &setting.HasConfigLevel, &setting.UserModificationPossible,
			&setting.UserModificationActive, &setting.XMLContentRaw,
			&setting.XMLContentParsed, &setting.XMLFilename, &setting.EffectiveValue,
			&setting.CreateTime, &setting.ChangeTime, &setting.CreateBy, &setting.ChangeBy,
		)
		if err != nil {
			return fmt.Errorf("failed to scan setting: %w", err)
		}

		// Parse the XML content to extract type information
		if err := m.parseSettingConfig(setting); err != nil {
			return fmt.Errorf("failed to parse config for %s: %w", setting.Name, err)
		}

		settings[setting.Name] = setting
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("error iterating rows: %w", err)
	}

	m.settings = settings
	m.overrides = make(map[string]string)
	return nil
}

// parseSettingConfig parses the JSON configuration from xml_content_parsed.
func (m *Manager) parseSettingConfig(setting *Setting) error {
	if setting.XMLContentParsed == "" {
		return nil
	}

	var config map[string]interface{}
	if err := json.Unmarshal([]byte(setting.XMLContentParsed), &config); err != nil {
		return fmt.Errorf("invalid JSON in xml_content_parsed: %w", err)
	}

	// Extract type information
	if t, ok := config["type"].(string); ok {
		setting.Type = t
	}

	// Extract default value
	if def, ok := config["default"]; ok {
		setting.Default = def
	}

	// Extract validation rules
	if val, ok := config["validation"].(string); ok {
		setting.Validation = val
	}

	// Extract min/max for integer fields
	if min, ok := config["min"].(float64); ok {
		minInt := int(min)
		setting.Min = &minInt
	}
	if max, ok := config["max"].(float64); ok {
		maxInt := int(max)
		setting.Max = &maxInt
	}

	// Extract dependencies
	if dep, ok := config["depends_on"].(string); ok {
		setting.DependsOn = dep
	}
	if depVal, ok := config["depends_value"].(string); ok {
		setting.DependsValue = depVal
	}

	// Extract options for select fields
	if opts, ok := config["options"].([]interface{}); ok {
		for _, opt := range opts {
			if optMap, ok := opt.(map[string]interface{}); ok {
				option := Option{}
				if val, ok := optMap["value"].(string); ok {
					option.Value = val
				}
				if label, ok := optMap["label"].(string); ok {
					option.Label = label
				}
				setting.Options = append(setting.Options, option)
			}
		}
	}

	return nil
}

// Get retrieves a configuration value. The cache lookup happens under the
// lock, but the modified-value DB query runs after releasing it, so a slow
// query never blocks Set or other readers.
func (m *Manager) Get(name string) (interface{}, error) {
	m.mutex.RLock()
	setting, exists := m.settings[name]
	var override string
	var hasOverride bool
	if exists {
		override, hasOverride = m.overrides[name]
	}
	// Snapshot the fields Get needs so the lock can be released before I/O.
	var snap *Setting
	if exists {
		c := *setting
		snap = &c
	}
	m.mutex.RUnlock()

	if !exists {
		return nil, fmt.Errorf("setting %s not found", name)
	}
	if hasOverride {
		return m.parseValue(override, snap.Type)
	}

	// Check for modified value first (outside the lock).
	modifiedValue, err := m.getModifiedValue(name)
	if err != nil {
		return nil, err
	}
	if modifiedValue != nil {
		return m.parseValue(modifiedValue.(string), snap.Type)
	}

	// Use default value
	return m.parseValue(snap.EffectiveValue, snap.Type)
}

// GetString retrieves a string configuration value.
func (m *Manager) GetString(name string) string {
	val, err := m.Get(name)
	if err != nil {
		return ""
	}
	if str, ok := val.(string); ok {
		return str
	}
	return fmt.Sprintf("%v", val)
}

// GetInt retrieves an integer configuration value.
func (m *Manager) GetInt(name string) int {
	val, err := m.Get(name)
	if err != nil {
		return 0
	}
	if i, ok := val.(int); ok {
		return i
	}
	if str, ok := val.(string); ok {
		if i, err := strconv.Atoi(str); err == nil {
			return i
		}
	}
	return 0
}

// GetBool retrieves a boolean configuration value.
func (m *Manager) GetBool(name string) bool {
	val, err := m.Get(name)
	if err != nil {
		return false
	}
	if b, ok := val.(bool); ok {
		return b
	}
	if str, ok := val.(string); ok {
		return strings.ToLower(str) == "true"
	}
	return false
}

// GetArray retrieves an array configuration value.
func (m *Manager) GetArray(name string) []string {
	val, err := m.Get(name)
	if err != nil {
		return nil
	}

	if str, ok := val.(string); ok {
		// Try to parse as JSON array
		var arr []string
		if err := json.Unmarshal([]byte(str), &arr); err == nil {
			return arr
		}
		// Fall back to comma-separated
		return strings.Split(str, ",")
	}

	return nil
}

// ErrInvalidSettingValue is returned when a stored setting value cannot be
// parsed as its declared type, instead of silently coercing it to a zero value.
var ErrInvalidSettingValue = fmt.Errorf("sysconfig: invalid setting value")

// parseValue converts string values to appropriate types, returning
// ErrInvalidSettingValue on malformed values.
func (m *Manager) parseValue(value, valueType string) (interface{}, error) {
	switch valueType {
	case "boolean":
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "true", "1":
			return true, nil
		case "false", "0":
			return false, nil
		}
		return nil, fmt.Errorf("%w: %q is not a boolean", ErrInvalidSettingValue, value)
	case "integer":
		i, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return nil, fmt.Errorf("%w: %q is not an integer", ErrInvalidSettingValue, value)
		}
		return i, nil
	case "array":
		if strings.HasPrefix(strings.TrimSpace(value), "[") {
			var arr []string
			if err := json.Unmarshal([]byte(value), &arr); err != nil {
				return nil, fmt.Errorf("%w: %q is not a JSON array", ErrInvalidSettingValue, value)
			}
			return arr, nil
		}
		return strings.Split(value, ","), nil
	default:
		return value, nil
	}
}

// getModifiedValue checks for user-modified values.
func (m *Manager) getModifiedValue(name string) (interface{}, error) {
	query := `
		SELECT effective_value 
		FROM sysconfig_modified 
		WHERE name = ? AND is_valid = 1
		ORDER BY change_time DESC
		LIMIT 1
	`

	var value sql.NullString
	err := m.db.QueryRow(database.ConvertPlaceholders(query), name).Scan(&value)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil //nolint:nilnil // No modified value
		}
		return nil, err
	}

	if !value.Valid {
		return nil, nil //nolint:nilnil
	}

	return value.String, nil
}

// Set updates a configuration value. The DB writes run outside the cache
// lock; on success the cached EffectiveValue and the override map are
// refreshed so a following Get sees the new value without re-querying.
func (m *Manager) Set(name, value string, userID int) error {
	m.mutex.RLock()
	setting, exists := m.settings[name]
	var snap *Setting
	if exists {
		c := *setting
		snap = &c
	}
	m.mutex.RUnlock()
	if !exists {
		return fmt.Errorf("setting %s not found", name)
	}

	if snap.IsReadonly {
		return fmt.Errorf("setting %s is read-only", name)
	}

	if !snap.UserModificationPossible {
		return fmt.Errorf("setting %s cannot be modified by users", name)
	}

	// Validate the value
	if err := m.validateValue(snap, value); err != nil {
		return fmt.Errorf("invalid value for %s: %w", name, err)
	}

	// Serialize the DB write with the cache refresh below: without this,
	// two concurrent Sets can write DB values in one order and refresh
	// the cache in the opposite order, leaving cache != DB.
	m.writeMu.Lock()
	defer m.writeMu.Unlock()

	// Insert or update in sysconfig_modified
	// The only unique key is (sysconfig_default_id, user_id) and user_id is
	// NULL for global values, so neither driver can upsert on it: update
	// the existing global row, insert when there is none.
	res, err := m.db.Exec(database.ConvertPlaceholders(`
		UPDATE sysconfig_modified
		SET effective_value = ?, change_by = ?, change_time = CURRENT_TIMESTAMP
		WHERE name = ? AND user_id IS NULL
	`), value, userID, name)
	if err != nil {
		return fmt.Errorf("failed to update setting: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		m.refreshCachedValue(name, value)
		return nil
	}

	_, err = m.db.Exec(database.ConvertPlaceholders(`
		INSERT INTO sysconfig_modified
		(sysconfig_default_id, name, user_id, effective_value, is_valid, user_modification_active,
		 is_dirty, reset_to_default, create_time, create_by, change_time, change_by)
		VALUES (?, ?, NULL, ?, 1, 0, 0, 0, CURRENT_TIMESTAMP, ?, CURRENT_TIMESTAMP, ?)
	`), snap.ID, name, value, userID, userID)
	if err != nil {
		return fmt.Errorf("failed to update setting: %w", err)
	}

	m.refreshCachedValue(name, value)
	return nil
}

// refreshCachedValue records a value written by Set in the cache.
func (m *Manager) refreshCachedValue(name, value string) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if m.overrides == nil {
		m.overrides = make(map[string]string)
	}
	m.overrides[name] = value
	if s, ok := m.settings[name]; ok {
		s.EffectiveValue = value
	}
}

// validateValue validates a configuration value.
func (m *Manager) validateValue(setting *Setting, value string) error {
	switch setting.Type {
	case "integer":
		i, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("must be an integer")
		}
		if setting.Min != nil && i < *setting.Min {
			return fmt.Errorf("must be at least %d", *setting.Min)
		}
		if setting.Max != nil && i > *setting.Max {
			return fmt.Errorf("must be at most %d", *setting.Max)
		}
	case "boolean":
		if value != "true" && value != "false" {
			return fmt.Errorf("must be true or false")
		}
	case "select":
		if len(setting.Options) > 0 {
			for _, opt := range setting.Options {
				if opt.Value == value {
					return nil
				}
			}
			return fmt.Errorf("must be one of the allowed options")
		}
	case "email":
		if !strings.Contains(value, "@") {
			return fmt.Errorf("must be a valid email address")
		}
	}

	// Additional validation using regex
	if setting.Validation != "" {
		re, err := regexp.Compile(setting.Validation)
		if err != nil {
			return fmt.Errorf("invalid validation pattern: %w", err)
		}
		if !re.MatchString(value) {
			return fmt.Errorf("must match pattern: %s", setting.Validation)
		}
	}

	return nil
}

// Deploy generates configuration files from database settings. Settings are
// snapshotted under the lock; the modified-value queries run unlocked.
func (m *Manager) Deploy(outputPath string) error {
	m.mutex.RLock()
	snapshot := make(map[string]*Setting, len(m.settings))
	for k, v := range m.settings {
		c := *v
		snapshot[k] = &c
	}
	overrides := make(map[string]string, len(m.overrides))
	for k, v := range m.overrides {
		overrides[k] = v
	}
	m.mutex.RUnlock()

	config := DeployedConfig{
		Version:   "1.0",
		Timestamp: time.Now(),
		Settings:  make(map[string]interface{}),
		Metadata: map[string]interface{}{
			"generated_by":   "GoatFlow SysConfig Manager",
			"total_settings": len(snapshot),
		},
	}

	// Collect all effective values
	for name, setting := range snapshot {
		var effectiveValue interface{}
		var err error
		if ov, ok := overrides[name]; ok {
			effectiveValue, err = m.parseValue(ov, setting.Type)
			if err != nil {
				return fmt.Errorf("failed to parse modified value for %s: %w", name, err)
			}
			config.Metadata[name+"_modified"] = true
			config.Settings[name] = effectiveValue
			continue
		}
		modifiedValue, err := m.getModifiedValue(name)
		if err != nil {
			return fmt.Errorf("failed to get modified value for %s: %w", name, err)
		}

		if modifiedValue != nil {
			effectiveValue, err = m.parseValue(modifiedValue.(string), setting.Type)
			if err != nil {
				return fmt.Errorf("failed to parse modified value for %s: %w", name, err)
			}
			config.Metadata[name+"_modified"] = true
		} else {
			effectiveValue, err = m.parseValue(setting.EffectiveValue, setting.Type)
			if err != nil {
				return fmt.Errorf("failed to parse value for %s: %w", name, err)
			}
		}

		config.Settings[name] = effectiveValue
	}

	// Write to YAML file
	data, err := yaml.Marshal(config)
	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(outputPath), 0750); err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}

	// Effective settings include credentials (SMTP, LDAP, ...): owner-only.
	if err := os.WriteFile(outputPath, data, 0600); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}

	m.mutex.Lock()
	m.deployed = true
	m.mutex.Unlock()
	return nil
}

// GetSettings returns all settings for UI display.
func (m *Manager) GetSettings() map[string]*Setting {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	// Return deep clones so callers cannot mutate the cached settings
	// (including their Options/Min/Max slices and pointers).
	result := make(map[string]*Setting, len(m.settings))
	for k, v := range m.settings {
		c := *v
		if v.Options != nil {
			c.Options = append([]Option(nil), v.Options...)
		}
		if v.Min != nil {
			min := *v.Min
			c.Min = &min
		}
		if v.Max != nil {
			max := *v.Max
			c.Max = &max
		}
		result[k] = &c
	}
	return result
}

// Reset resets a setting to its default value.
func (m *Manager) Reset(name string, userID int) error {
	// Read the default first so a failed lookup leaves the modified value
	// (and the cache) untouched instead of deleting the override while
	// the cached EffectiveValue still holds the modified value.
	var defaultValue sql.NullString
	err := m.db.QueryRow(database.ConvertPlaceholders(`
		SELECT effective_value FROM sysconfig_default WHERE name = ? LIMIT 1
	`), name).Scan(&defaultValue)
	if err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("setting %s not found", name)
		}
		return fmt.Errorf("failed to read default for %s: %w", name, err)
	}

	if _, err := m.db.Exec(database.ConvertPlaceholders(`
		DELETE FROM sysconfig_modified
		WHERE name = ?
	`), name); err != nil {
		return err
	}
	m.mutex.Lock()
	delete(m.overrides, name)
	if s, ok := m.settings[name]; ok {
		s.EffectiveValue = defaultValue.String
	}
	m.mutex.Unlock()
	return nil
}
