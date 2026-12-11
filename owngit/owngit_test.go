package owngit

import (
	"slices"
	"strings"
	"testing"
)

func TestArgs(t *testing.T) {
	for _, set := range [][]string{Args("status"), ReadArgs("status")} {
		for _, want := range []string{"core.fsmonitor=", "log.showSignature=false", "safe.bareRepository=explicit"} {
			if !slices.Contains(set, want) {
				t.Errorf("%v lacks %s", set, want)
			}
		}
		if set[len(set)-1] != "status" {
			t.Errorf("%v doesn't end with the command", set)
		}
	}
	hooksOff := func(a string) bool { return strings.HasPrefix(a, "core.hooksPath=") }
	if !slices.ContainsFunc(ReadArgs(), hooksOff) {
		t.Error("ReadArgs keeps hooks on")
	}
	if slices.ContainsFunc(Args(), hooksOff) {
		t.Error("Args switches hooks off")
	}
}
