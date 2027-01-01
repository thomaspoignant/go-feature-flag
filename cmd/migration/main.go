// Command migration lets the official SDKs of other feature flag services use GO Feature Flag by changing one URL.
package main

import (
	"fmt"
	"os"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/cli"
	_ "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/all"
	_ "github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/all"
)

func main() {
	if err := cli.New().Execute(); err != nil {
		code, text := cli.ExitCode(err), err.Error()
		if code == 1 {
			text = "Error: " + text
		}
		_, _ = fmt.Fprintln(os.Stderr, text)
		os.Exit(code)
	}
}
