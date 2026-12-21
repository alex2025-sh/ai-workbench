package contract

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// ---------- 4. Forms ----------
//
// A form is a flat JSON Schema object: every property is a string, number,
// integer, boolean or enum. This is the same limit MCP elicitation puts on its
// form mode, so one definition renders as the right-panel form, a Lark card or
// an elicitation request. Anything richer goes into a sandboxed iframe.

var flatTypes = map[string]bool{"string": true, "number": true, "integer": true, "boolean": true}

// ValidateFlatForm checks that schema is a flat object form.
func ValidateFlatForm(schema json.RawMessage) error {
	var s struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schema, &s); err != nil {
		return fmt.Errorf("form: invalid json: %w", err)
	}
	if s.Type != "object" || len(s.Properties) == 0 {
		return fmt.Errorf("form: must be an object with properties")
	}
	keys := make([]string, 0, len(s.Properties))
	for k := range s.Properties {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var p struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(s.Properties[k], &p); err != nil {
			return fmt.Errorf("form: field %q: %w", k, err)
		}
		if !flatTypes[p.Type] {
			return fmt.Errorf("form: field %q has type %q; forms only take flat string, number, integer, boolean or enum fields", k, p.Type)
		}
	}
	if _, err := compile(schema); err != nil {
		return err
	}
	return nil
}

// ValidateValues checks values against a form schema.
func ValidateValues(schema, values json.RawMessage) error {
	s, err := compile(schema)
	if err != nil {
		return err
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(values))
	if err != nil {
		return fmt.Errorf("form: values: %w", err)
	}
	if err := s.Validate(inst); err != nil {
		return fmt.Errorf("form: %v", err)
	}
	return nil
}

// Hash is a stable hash of a JSON value, used to bind a confirmation token to
// exactly the values a person saw.
func Hash(v json.RawMessage) string {
	var x any
	if err := json.Unmarshal(v, &x); err != nil {
		sum := sha256.Sum256(v)
		return hex.EncodeToString(sum[:])
	}
	canon, _ := json.Marshal(x) // encoding/json sorts map keys
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:])
}

func compile(schema json.RawMessage) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		return nil, fmt.Errorf("form: schema: %w", err)
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	id := "mem://form/" + Hash(schema)
	if err := c.AddResource(id, doc); err != nil {
		return nil, err
	}
	return c.Compile(id)
}
