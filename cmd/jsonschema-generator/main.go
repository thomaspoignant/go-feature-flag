package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"

	"github.com/invopop/jsonschema"
	"github.com/jessevdk/go-flags"
	"github.com/thomaspoignant/go-feature-flag/model/dto"
)

func main() {
	var opts struct {
		SchemaLocation string `long:"schema-location" description:"Location where the schema will be saved." required:"true"` //nolint: lll
	}

	_, err := flags.Parse(&opts)
	if err != nil {
		log.Fatal("impossible to parse command line parameters", err)
	}

	if opts.SchemaLocation == "" {
		log.Fatal("schema-location is required")
	}

	prettyJSONSchema, err := generate()
	if err != nil {
		log.Fatal("impossible to generate the jsonschema: ", err)
	}

	fmt.Println("Writing jsonschema to", opts.SchemaLocation)
	err = os.WriteFile(opts.SchemaLocation, prettyJSONSchema, 0600)
	if err != nil {
		log.Fatalf("impossible to write jsonschema file to %s: %s", opts.SchemaLocation, err)
	}
}

// generate returns the schema of a flag file.
func generate() ([]byte, error) {
	schema := jsonschema.Reflect(map[string]dto.DTO{})
	if err := addGuardedRollout(schema); err != nil {
		return nil, err
	}
	jsonSchema, err := schema.MarshalJSON()
	if err != nil {
		return nil, err
	}
	return PrettyString(string(jsonSchema))
}

// PrettyString will prettify the JSON string
func PrettyString(str string) ([]byte, error) {
	var prettyJSON bytes.Buffer
	if err := json.Indent(&prettyJSON, []byte(str), "", "    "); err != nil {
		return []byte(""), err
	}
	return prettyJSON.Bytes(), nil
}
