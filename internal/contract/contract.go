// Pacote contract valida eventos contra o schema alert-event do triage-contract.
package contract

import (
	"bytes"
	_ "embed"
	"fmt"
	"sync"

	"github.com/dlclark/regexp2"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"sigs.k8s.io/yaml"
)

//go:embed alert-event.yaml
var schemaYAML []byte

var (
	once   sync.Once
	schema *jsonschema.Schema
	errSch error
)

// ecma adapta regexp2: o schema usa lookahead negativo, que o regexp da stdlib rejeita.
type ecma struct{ re *regexp2.Regexp }

func (e ecma) String() string { return e.re.String() }
func (e ecma) MatchString(s string) bool {
	ok, err := e.re.MatchString(s)
	return err == nil && ok
}

func engine(p string) (jsonschema.Regexp, error) {
	re, err := regexp2.Compile(p, regexp2.ECMAScript)
	if err != nil {
		return nil, err
	}
	return ecma{re}, nil
}

func compile() (*jsonschema.Schema, error) {
	// a cópia é YAML; o compilador só lê JSON-compatível
	j, err := yaml.YAMLToJSON(schemaYAML)
	if err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(j))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.UseRegexpEngine(engine)
	if err := c.AddResource("alert-event.json", doc); err != nil {
		return nil, err
	}
	return c.Compile("alert-event.json")
}

// Validate devolve nil se eventJSON é um alert-event válido.
func Validate(eventJSON []byte) error {
	once.Do(func() { schema, errSch = compile() })
	if errSch != nil {
		return fmt.Errorf("contract: schema: %w", errSch)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(eventJSON))
	if err != nil {
		return fmt.Errorf("contract: json: %w", err)
	}
	return schema.Validate(inst)
}
