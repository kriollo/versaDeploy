package config

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// The JSON Schema for deploy.yml (deploy.schema.json) is written by hand for the
// editors. These tests keep it in sync with the Go structs: every YAML key of the
// config types must exist in the schema at the same path, and every property of
// the schema must be a real config key (no invented options).

func loadSchema(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile("../../deploy.schema.json")
	if err != nil {
		t.Fatalf("read deploy.schema.json: %v", err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("deploy.schema.json is not valid JSON: %v", err)
	}
	if got := schema["$schema"]; got != "https://json-schema.org/draft/2020-12/schema" {
		t.Errorf("$schema = %v, want the draft 2020-12 URL", got)
	}
	return schema
}

func TestSchemaMatchesConfigStructs(t *testing.T) {
	schema := loadSchema(t)

	goPaths := map[string]bool{}
	collectGoPaths(reflect.TypeOf(Config{}), "", goPaths)

	schemaPaths := map[string]bool{}
	collectSchemaPaths(schema, schema, "", schemaPaths)

	var missing, extra []string
	for p := range goPaths {
		if !schemaPaths[p] {
			missing = append(missing, p)
		}
	}
	for p := range schemaPaths {
		if !goPaths[p] {
			extra = append(extra, p)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)

	for _, p := range missing {
		t.Errorf("config key %q is missing from deploy.schema.json", p)
	}
	for _, p := range extra {
		t.Errorf("deploy.schema.json documents %q, which is not a config key", p)
	}
}

// collectGoPaths walks the config structs and records every YAML path
// (map keys become "*").
func collectGoPaths(t reflect.Type, path string, out map[string]bool) {
	for {
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			t = t.Elem()
			continue
		}
		break
	}
	switch t.Kind() {
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			if name == "" || name == "-" {
				continue
			}
			p := joinPath(path, name)
			out[p] = true
			elem := f.Type
			for {
				switch elem.Kind() {
				case reflect.Pointer, reflect.Slice, reflect.Array:
					elem = elem.Elem()
					continue
				}
				break
			}
			if elem == reflect.TypeOf(HookConfig{}) {
				// HookConfig's custom UnmarshalYAML accepts a string or {parallel: [...]}
				out[joinPath(p, "parallel")] = true
				continue
			}
			collectGoPaths(f.Type, p, out)
		}
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			p := joinPath(path, "*")
			out[p] = true
			collectGoPaths(t.Elem(), p, out)
		}
	}
}

// collectSchemaPaths records every property path of the schema, resolving $refs
// and following additionalProperties (map values) and items (list elements).
func collectSchemaPaths(root, node any, path string, out map[string]bool) {
	m, ok := node.(map[string]any)
	if !ok {
		return
	}
	if ref, ok := m["$ref"].(string); ok {
		target := resolveRef(root, ref)
		if target == nil {
			return
		}
		collectSchemaPaths(root, target, path, out)
		return
	}
	for _, key := range []string{"oneOf", "anyOf", "allOf"} {
		branches, ok := m[key].([]any)
		if !ok {
			continue
		}
		for _, b := range branches {
			collectSchemaPaths(root, b, path, out)
		}
	}
	if props, ok := m["properties"].(map[string]any); ok {
		for name, sub := range props {
			p := joinPath(path, name)
			out[p] = true
			collectSchemaPaths(root, sub, p, out)
		}
	}
	if ap, ok := m["additionalProperties"]; ok {
		if _, isBool := ap.(bool); !isBool {
			p := joinPath(path, "*")
			out[p] = true
			collectSchemaPaths(root, ap, p, out)
		}
	}
	if items, ok := m["items"]; ok {
		collectSchemaPaths(root, items, path, out)
	}
}

func resolveRef(root any, ref string) any {
	if !strings.HasPrefix(ref, "#/") {
		return nil
	}
	node := any(root)
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		m, ok := node.(map[string]any)
		if !ok {
			return nil
		}
		node = m[part]
	}
	return node
}

func joinPath(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}
