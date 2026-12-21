package registry

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"bywork.internal/pluginruntime/contract"
)

//go:embed manifest.schema.json
var manifestSchema []byte

// Manifest is a plugin package. It holds declarations and remote endpoints,
// never executable code: nothing in it is loaded into the platform process.
type Manifest struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	DisplayName string   `json:"displayName"`
	Description string   `json:"description"`
	Owner       Owner    `json:"owner"`
	Bindings    Bindings `json:"bindings"`
	Permissions []string `json:"permissions"`
	Contributes struct {
		Skills       []Skill                    `json:"skills"`
		Capabilities []contract.Capability      `json:"capabilities"`
		Processes    []ProcessRef               `json:"processes"`
		Forms        map[string]json.RawMessage `json:"forms"`
		TaskTypes    []json.RawMessage          `json:"taskTypes"`
	} `json:"contributes"`
}

type Owner struct {
	Team    string `json:"team"`
	Contact string `json:"contact"`
}

type Bindings struct {
	TaskTypes []string `json:"taskTypes"`
	Entries   []string `json:"entries"`
}

// Skill is text for the model. Only Description stays in context; Body loads on use.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Body        string `json:"body,omitempty"`
}

// ProcessRef points at a business system's external process adapter.
type ProcessRef struct {
	Type     string `json:"type"`
	Endpoint string `json:"endpoint"`
}

// Namespace is the prefix every capability and process of this plugin must use.
func (m Manifest) Namespace() string { return strings.ReplaceAll(m.Name, "-", "_") + "." }

// Level is the integration level the package actually needs, read from what it contains:
//
//	1 configuration only, 2 configuration plus existing capabilities,
//	3 new stateless capabilities, 4 an external process owned by the business system.
func (m Manifest) Level() int {
	switch {
	case len(m.Contributes.Processes) > 0:
		return 4
	case len(m.Contributes.Capabilities) > 0:
		return 3
	}
	for _, tt := range m.Contributes.TaskTypes {
		if bytes.Contains(tt, []byte(`"skill_call"`)) {
			return 2
		}
	}
	return 1
}

var (
	mOnce sync.Once
	mSch  *jsonschema.Schema
	mErr  error
)

// ParseManifest checks raw against the manifest schema and decodes it.
func ParseManifest(raw []byte) (Manifest, []Problem) {
	mOnce.Do(func() {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(manifestSchema))
		if err != nil {
			mErr = err
			return
		}
		c := jsonschema.NewCompiler()
		if err := c.AddResource("https://schemas.bywork.internal/plugin.v2.schema.json", doc); err != nil {
			mErr = err
			return
		}
		mSch, mErr = c.Compile("https://schemas.bywork.internal/plugin.v2.schema.json")
	})
	if mErr != nil {
		return Manifest{}, []Problem{{Code: "internal", Message: mErr.Error()}}
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return Manifest{}, []Problem{{Code: "invalid_json", Message: err.Error()}}
	}
	if err := mSch.Validate(inst); err != nil {
		return Manifest{}, []Problem{{Code: "manifest_schema", Message: fmt.Sprint(err)}}
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, []Problem{{Code: "invalid_json", Message: err.Error()}}
	}
	return m, nil
}
