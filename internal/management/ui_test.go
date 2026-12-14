package management

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestToolCatalog(t *testing.T) {
	if v, err := loadCatalog(""); err != nil || v != "{}" {
		t.Fatal("catalog should be optional")
	}
	path := t.TempDir() + "/catalog.json"
	if err := os.WriteFile(path, []byte(`{"t":["stale"],"t":["current"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := loadCatalog(path); err != nil || got != `{"t":["current"]}` {
		t.Fatal("catalog contains unvalidated duplicate keys")
	}
	for _, input := range []string{`null`, `{"t":null}`, `{"t":"a"}`, `{"t":[""]}`, `{"t":["tool","tool"]}`, `{"t":["x\u0000"]}`, `{"t":["one","two"]}`} {
		if err := os.WriteFile(path, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := loadCatalog(path)
		if (err == nil) != (input == `{"t":["one","two"]}`) {
			t.Errorf("unexpected validation for %q", input)
		}
	}
}

func TestUIRoutes(t *testing.T) {
	s := (&server{}).routes()
	for path, status := range map[string]int{"/": 200, "/app.js": 200, "/app.css": 200, "/ui/": 404, "/v1/me": 401, "/v1/unknown": 404} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s returned %d", path, w.Code)
		}
		if status == 200 && (!strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") || w.Body.Len() == 0) {
			t.Errorf("unsafe or missing asset %s", path)
		}
	}
}
