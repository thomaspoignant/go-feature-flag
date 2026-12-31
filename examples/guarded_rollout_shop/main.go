// Command guarded_rollout_shop is a live bench of the guarded rollouts: a small shop made of several processes, a load
// generator, faults that only exist in the new variation, and a runner that compares the ways to release it.
package main

import (
	"fmt"
	"os"
)

const usage = `usage: guarded_rollout_shop <command> [flags]

  suite    run releases with faults, guarded and not, and compare them
  chaos    break Prometheus, the relay proxies and the flag file during guarded releases

and the processes that these commands start:
  gateway, catalog, checkout, payment, inventory, load
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	commands := map[string]func([]string) error{
		"suite": runSuite, "chaos": runChaos, "load": runLoad,
		"gateway": runGateway, "catalog": runCatalog, "checkout": runCheckout,
		"payment": runPayment, "inventory": runInventory,
	}
	command, ok := commands[os.Args[1]]
	if !ok {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err := command(os.Args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}
