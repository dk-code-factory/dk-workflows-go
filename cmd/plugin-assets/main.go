// plugin-assets regenerates the thin plugin package from the embedded catalog.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
)

func main() {
	output := flag.String("output", ".", "plugin root directory")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected positional arguments")
		os.Exit(1)
	}
	if err := plugin.WriteBundle(*output); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
