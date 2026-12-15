// Package reswatch holds the files that are compiled into the res-watch binary:
// the web UI (static/) and the deploy templates the setup wizard renders (templates/).
package reswatch

import (
	"embed"
	"io/fs"
)

// Version is printed by --version and in the startup line. It is a variable so release
// builds can set it: -ldflags "-X github.com/AbrarDW/res-watch.Version=1.2.3".
// Bump it here before tagging: the release workflow rejects a tag that does not match.
var Version = "0.2.0"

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
