package management

import (
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"cred-broker/internal/broker"
)

func TestBatchBindingInput(t *testing.T) {
	var s server
	reject := func(method, body string) {
		t.Helper()
		r := httptest.NewRequest(method, "/v1/bindings/g/k/t", strings.NewReader(body))
		if err := s.bindOperations(httptest.NewRecorder(), r, broker.Change{}); err != errBadInput {
			t.Fatalf("%s accepted invalid batch: %v", method, err)
		}
	}
	reject("PUT", `{"operations":["echo"]}`)
	reject("PUT", `{"operations":["echo"],"credentialId":"wrong"}`)
	reject("DELETE", `{"operations":["echo"],"credentialId":null}`)
	reject("DELETE", `{"operations":["echo"]} {}`)
	reject("DELETE", `{"operations":["echo"]}`+strings.Repeat(" ", 32<<10))
	ops := make([]string, 101)
	for i := range ops {
		ops[i] = strconv.Itoa(i)
	}
	for _, names := range [][]string{
		nil, {}, ops, {"echo", "echo"}, {"echo", ""}, {"echo", " \t"},
		{"a\rb"}, {"a\nb"}, {"a\x00b"}, {strings.Repeat("a", 257)},
	} {
		data, _ := json.Marshal(names)
		reject("PUT", `{"credentialId":"`+broker.ID()+`","operations":`+string(data)+`}`)
		reject("DELETE", `{"operations":`+string(data)+`}`)
	}
	if !validOperations([]string{"echo", "ECHO", "tools/list", strings.Repeat("a", 256)}) {
		t.Fatal("valid raw names rejected")
	}
}
