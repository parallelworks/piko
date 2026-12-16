package hooks

import "testing"

func TestExpandEnvBracelessForm(t *testing.T) {
	lookup := func(name string) (string, bool) { return "tok-" + name, true }
	out, err := expandEnv("Bearer $MY_TOKEN and ${OTHER}", []string{"MY_TOKEN", "OTHER"}, lookup)
	if err != nil || out != "Bearer tok-MY_TOKEN and tok-OTHER" {
		t.Errorf("got (%q, %v)", out, err)
	}
	if _, err := expandEnv("x $SECRET", nil, lookup); err == nil {
		t.Error("non-allowlisted brace-less ref must error")
	}
}
