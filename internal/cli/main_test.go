package cli

import (
	"os"
	"testing"

	"github.com/specscore/codegrapher/internal/upgrade"
)

// An upgrade report starts its own program again to read libraries, which in
// tests is this one.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == upgrade.ReaderCommand {
		if upgrade.Read(os.Stdin, os.Stdout) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}
