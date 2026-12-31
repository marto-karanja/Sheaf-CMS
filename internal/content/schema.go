package content

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// Schema is the subset of JSON Schema used for block and section props:
// type, properties, required, additionalProperties, enum, minimum, maximum,
// minLength, maxLength, pattern, items, maxItems, description and default.
// Schemas are published unchanged to agents (get_schema), so they stay
// standard JSON Schema; only the validator is ours.
type Schema struct {
	Type                 string             `json:"type,omitempty"`
	Description          string             `json:"description,omitempty"`
	Properties           map[string]*Schema `json:"properties,omitempty"`
	Required             []string           `json:"required,omitempty"`
	AdditionalProperties *bool              `json:"additionalProperties,omitempty"`
	Enum                 []any              `json:"enum,omitempty"`
	Minimum              *float64           `json:"minimum,omitempty"`
	Maximum              *float64           `json:"maximum,omitempty"`
	MinLength            *int               `json:"minLength,omitempty"`
	MaxLength            *int               `json:"maxLength,omitempty"`
	Pattern              string             `json:"pattern,omitempty"`
	Items                *Schema            `json:"items,omitempty"`
	MaxItems             *int               `json:"maxItems,omitempty"`
	Default              any                `json:"default,omitempty"`

	re *regexp.Regexp
}

// FieldError is one validation failure at a JSON path such as
// "blocks[2].props.level".
type FieldError struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

func (e FieldError) String() string { return e.Path + ": " + e.Message }

// ValidationError collects every failure found in one pass.
type ValidationError struct {
	Errors []FieldError `json:"errors"`
}

func (e *ValidationError) Error() string {
	parts := make([]string, 0, len(e.Errors))
	for _, fe := range e.Errors {
		parts = append(parts, fe.String())
	}
	return "validation failed: " + strings.Join(parts, "; ")
}

// ParseSchema decodes and compiles a schema.
func ParseSchema(data []byte) (*Schema, error) {
	var s Schema
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	if err := s.compile(); err != nil {
		return nil, err
	}
	return &s, nil
}

// UnmarshalJSON compiles patterns as the schema is decoded, so schemas
// embedded in other JSON (theme.json) are ready to use.
func (s *Schema) UnmarshalJSON(data []byte) error {
	type plain Schema
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*s = Schema(p)
	return s.compileSelf()
}

func (s *Schema) compileSelf() error {
	if s.Pattern != "" && s.re == nil {
		re, err := regexp.Compile(s.Pattern)
		if err != nil {
			return fmt.Errorf("bad pattern %q: %w", s.Pattern, err)
		}
		s.re = re
	}
	return nil
}

func (s *Schema) compile() error {
	if s == nil {
		return nil
	}
	if err := s.compileSelf(); err != nil {
		return err
	}
	for _, p := range s.Properties {
		if err := p.compile(); err != nil {
			return err
		}
	}
	return s.Items.compile()
}

// Validate checks v (decoded JSON: map[string]any, []any, float64, string,
// bool, nil) and appends failures to errs.
func (s *Schema) Validate(v any, path string, errs *[]FieldError) {
	if s == nil || len(*errs) >= 100 {
		return
	}
	add := func(msg string) { *errs = append(*errs, FieldError{Path: path, Message: msg}) }

	switch s.Type {
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			add("must be an object")
			return
		}
		for _, r := range s.Required {
			if _, ok := m[r]; !ok {
				*errs = append(*errs, FieldError{Path: join(path, r), Message: "is required"})
			}
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			ps, ok := s.Properties[k]
			if !ok {
				if s.AdditionalProperties != nil && !*s.AdditionalProperties {
					*errs = append(*errs, FieldError{Path: join(path, k), Message: "is not an allowed property" + allowedHint(s)})
				}
				continue
			}
			ps.Validate(m[k], join(path, k), errs)
		}
	case "array":
		a, ok := v.([]any)
		if !ok {
			add("must be an array")
			return
		}
		if s.MaxItems != nil && len(a) > *s.MaxItems {
			add(fmt.Sprintf("must have at most %d items", *s.MaxItems))
		}
		for i, item := range a {
			s.Items.Validate(item, fmt.Sprintf("%s[%d]", path, i), errs)
		}
	case "string":
		str, ok := v.(string)
		if !ok {
			add("must be a string")
			return
		}
		n := utf8.RuneCountInString(str)
		if s.MinLength != nil && n < *s.MinLength {
			add(fmt.Sprintf("must be at least %d characters", *s.MinLength))
		}
		if s.MaxLength != nil && n > *s.MaxLength {
			add(fmt.Sprintf("must be at most %d characters", *s.MaxLength))
		}
		if s.re != nil && !s.re.MatchString(str) {
			add(fmt.Sprintf("must match %s", s.Pattern))
		}
	case "integer", "number":
		f, ok := toFloat(v)
		if !ok || (s.Type == "integer" && f != math.Trunc(f)) {
			add("must be " + article(s.Type))
			return
		}
		if s.Minimum != nil && f < *s.Minimum {
			add(fmt.Sprintf("must be at least %v", *s.Minimum))
		}
		if s.Maximum != nil && f > *s.Maximum {
			add(fmt.Sprintf("must be at most %v", *s.Maximum))
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			add("must be a boolean")
			return
		}
	}

	if len(s.Enum) > 0 {
		for _, e := range s.Enum {
			if equalJSON(e, v) {
				return
			}
		}
		opts := make([]string, len(s.Enum))
		for i, e := range s.Enum {
			opts[i] = fmt.Sprint(e)
		}
		add("must be one of: " + strings.Join(opts, ", "))
	}
}

func allowedHint(s *Schema) string {
	if len(s.Properties) == 0 {
		return " (this object takes no properties)"
	}
	keys := make([]string, 0, len(s.Properties))
	for k := range s.Properties {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return " (allowed: " + strings.Join(keys, ", ") + ")"
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func article(t string) string {
	if t == "integer" {
		return "an integer"
	}
	return "a number"
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func equalJSON(a, b any) bool {
	if fa, ok := toFloat(a); ok {
		fb, ok := toFloat(b)
		return ok && fa == fb
	}
	return a == b
}

// normalizeJSON round-trips a value through JSON so Go-built props
// ([]string, int, structs) validate the same as decoded JSON.
func normalizeJSON(m map[string]any) (map[string]any, error) {
	if len(m) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}
