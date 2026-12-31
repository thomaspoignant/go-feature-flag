// Command flagctl changes the share of the users that get one variation, in a flag file of GO Feature Flag:
//
//	flagctl <file> <flag> <variation> <percentage>
//
// The rest of the users get "off". It replaces the default rule of the flag and leaves the rest of the file as it is.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"gopkg.in/yaml.v3"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "flagctl:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 4 {
		return errors.New("usage: flagctl <file> <flag> <variation> <percentage>")
	}
	file, flag, variation := args[0], args[1], args[2]
	percentage, err := strconv.ParseFloat(args[3], 64)
	if err != nil || percentage < 0 || percentage > 100 {
		return fmt.Errorf("the percentage %q is not between 0 and 100", args[3])
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	updated, err := setShare(raw, flag, variation, percentage)
	if err != nil {
		return err
	}
	// A rename, so the relay proxy never reads half a file.
	tmp := filepath.Join(filepath.Dir(file), "."+filepath.Base(file)+".tmp")
	if err := os.WriteFile(tmp, updated, 0o644); err != nil { //nolint:gosec // the relay proxy has another user
		return err
	}
	return os.Rename(tmp, file)
}

func setShare(raw []byte, flag, variation string, percentage float64) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, errors.New("the file is empty")
	}
	flagNode := child(doc.Content[0], flag)
	if flagNode == nil {
		return nil, fmt.Errorf("there is no flag %q", flag)
	}
	variations := child(flagNode, "variations")
	if variations == nil || child(variations, variation) == nil || child(variations, "off") == nil {
		return nil, fmt.Errorf("the flag %q needs the variations %q and \"off\"", flag, variation)
	}
	rule := child(flagNode, "defaultRule")
	if rule == nil {
		return nil, fmt.Errorf("the flag %q has no default rule", flag)
	}
	shares := map[string]float64{variation: percentage}
	if variation != "off" {
		shares["off"] = 100 - percentage
	} else if percentage != 100 {
		return nil, errors.New("the variation \"off\" can only be set to 100")
	}
	return encode(&doc, rule, shares)
}

func encode(doc, rule *yaml.Node, shares map[string]float64) ([]byte, error) {
	if err := rule.Encode(map[string]any{"percentage": shares}); err != nil {
		return nil, err
	}
	return yaml.Marshal(doc)
}

func child(node *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}
