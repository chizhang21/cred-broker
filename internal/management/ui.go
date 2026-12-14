package management

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"os"
	"strings"

	"cred-broker/internal/broker"
)

// The catalog supplies names for the picker. Authorization still uses the
// exact binding and the gateway's independent tool policy.
func loadCatalog(path string) (string, error) {
	if path == "" {
		return "{}", nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("tool catalog unavailable")
	}
	var catalog map[string][]string
	if json.Unmarshal(raw, &catalog) != nil || catalog == nil {
		return "", errors.New("expected a tool catalog object")
	}
	for target, operations := range catalog {
		if strings.TrimSpace(target) == "" || !validPath(broker.Change{Target: target}) || operations == nil {
			return "", errors.New("invalid catalog target")
		}
		if !validOperations(operations) {
			return "", errors.New("invalid or duplicate catalog operation")
		}
	}
	// Feed both SQL engines the validated values, including for repeated JSON keys.
	raw, err = json.Marshal(catalog)
	return string(raw), err
}

//go:embed ui/*
var assets embed.FS

func mountUI(mux *http.ServeMux, local bool) {
	for _, file := range []struct{ path, name, mime string }{
		{"/{$}", "index.html", "text/html"},
		{"/app.css", "app.css", "text/css"},
		{"/app.js", "app.js", "text/javascript"},
	} {
		content, err := assets.ReadFile("ui/" + file.name)
		if err != nil {
			panic(err)
		}
		if file.name == "index.html" {
			var page bytes.Buffer
			index := template.Must(template.New(file.name).Parse(string(content)))
			if err := index.Execute(&page, local); err != nil {
				panic(err)
			}
			content = page.Bytes()
		}
		mux.HandleFunc("GET "+file.path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", file.mime+"; charset=utf-8")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
			w.Write(content)
		})
	}
}
