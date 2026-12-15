// Command notices writes the licences of everything that is compiled into the res-watch binary:
// Go itself, the linked Go modules and the files in static/vendor.
//
//	go run ./packaging/notices THIRD_PARTY_NOTICES.txt      (from the repository root)
//
// The packaging scripts run it for every build, so the list always matches go.mod.
package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// every system a release is built for: the linked modules differ between them
var systems = []string{"linux", "darwin", "windows"}

var noticeFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents)`)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: go run ./packaging/notices OUTPUT")
		os.Exit(2)
	}
	text, err := build()
	if err == nil {
		err = os.WriteFile(os.Args[1], text, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}

func build() ([]byte, error) {
	var out bytes.Buffer
	out.WriteString("res-watch is released under the MIT licence (see LICENSE). It includes the software below,\n" +
		"which keeps its own licences.\n")

	goroot, err := goCmd("", "env", "GOROOT")
	if err != nil {
		return nil, err
	}
	if err := section(&out, "Go standard library and runtime", strings.TrimSpace(goroot)); err != nil {
		return nil, err
	}
	modules, err := linkedModules()
	if err != nil {
		return nil, err
	}
	for _, m := range modules {
		if err := section(&out, m[0], m[1]); err != nil {
			return nil, err
		}
	}
	// ECharts contains zrender and d3 code; ECharts-GL contains ClayGL
	if err := section(&out, "Web interface", filepath.Join("static", "vendor")); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// linkedModules returns {"path version", directory} for each module linked on any system, sorted.
func linkedModules() ([][2]string, error) {
	found := map[string]string{}
	for _, goos := range systems {
		list, err := goCmd(goos, "list", "-deps", "-f",
			"{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}\t{{.Dir}}{{end}}{{end}}", "./cmd/reswatch")
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(list, "\n") {
			if name, dir, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok {
				found[name] = dir
			}
		}
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("no modules found")
	}
	var out [][2]string
	for name, dir := range found {
		out = append(out, [2]string{name, dir})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out, nil
}

// section appends every licence file in dir. Finding none is an error: it must not ship unnoticed.
func section(out *bytes.Buffer, title, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() || !noticeFile.MatchString(e.Name()) {
			continue
		}
		text, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		text = bytes.TrimSpace(bytes.ReplaceAll(text, []byte("\r\n"), []byte("\n")))
		fmt.Fprintf(out, "\n%s\n%s: %s\n%s\n\n%s\n", strings.Repeat("=", 80), title, e.Name(), strings.Repeat("=", 80), text)
		n++
	}
	if n == 0 {
		return fmt.Errorf("no licence file for %s in %s", title, dir)
	}
	return nil
}

func goCmd(goos string, args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if goos != "" {
		cmd.Env = append(cmd.Env, "GOOS="+goos, "GOARCH=amd64")
	}
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %w", args[0], err)
	}
	return string(out), nil
}
