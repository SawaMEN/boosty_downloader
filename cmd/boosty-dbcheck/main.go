// Compatibility entry point for developers and older installations.
package main

import (
	"os"

	"github.com/SawaMEN/boosty_downloader/internal/dbcheck"
)

func main() {
	dbcheck.Run(os.Args[1:])
}
