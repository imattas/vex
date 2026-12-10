// Command bench records process-level benchmark samples for the Vex toolchain.
package main

import (
	"fmt"
	"os"

	"vex/internal/bench"
)

func main() {
	if err := bench.Run(os.Args[1:], bench.Defaults{}, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}
