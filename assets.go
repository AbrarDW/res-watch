// Package reswatch holds the files that are compiled into the res-watch binary:
// the web UI (static/) and the deploy templates the setup wizard renders (templates/).
package reswatch

import (
	"embed"
	"io/fs"
)

// Version is printed by --version and in the startup line.
const Version = "0.2.0"

//go:embed all:static
var staticFS embed.FS

//go:embed templates
var templatesFS embed.FS

// Static is the web UI, rooted at static/.
func Static() fs.FS {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	return sub
}

// Template returns the text of one deploy template (templates/<name>).
func Template(name string) (string, error) {
	b, err := templatesFS.ReadFile("templates/" + name)
	return string(b), err
}
