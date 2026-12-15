package jsonkeep

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"
)

type limits struct {
	Required bool `json:"required,omitempty"`
}

type inner struct {
	limits
	Enabled *bool  `json:"enabled,omitempty"`
	Mode    string `json:"mode,omitempty"`
	hidden  bool
}

type outer struct {
	Name     string    `json:"name,omitempty"`
	Inner    *inner    `json:"inner,omitempty"`
	At       time.Time `json:"at,omitzero"`
	Skipped  string    `json:"-"`
	Untagged int
	private  string
}

func TestFieldsOfNamesWhatEncodingJSONWrites(t *testing.T) {
	got := slices.Sorted(maps.Keys(fieldsOf(reflect.TypeFor[outer]())))
	if want := []string{"Untagged", "at", "inner", "name"}; !slices.Equal(got, want) {
		t.Errorf("outer's fields = %v, want %v", got, want)
	}
	got = slices.Sorted(maps.Keys(fieldsOf(reflect.TypeFor[*inner]())))
	if want := []string{"enabled", "mode", "required"}; !slices.Equal(got, want) {
		t.Errorf("inner's fields = %v, want %v", got, want)
	}
}

func TestUnknownAndMarshalRoundTrip(t *testing.T) {
	data := []byte(`{"name":"n","Untagged":1,"other":{"a":[1,2]},"more":"x"}`)
	unknown, err := Unknown(data, reflect.TypeFor[outer]())
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(unknown)); !slices.Equal(got, []string{"more", "other"}) {
		t.Fatalf("unknown = %v", got)
	}
	out, err := Marshal(outer{Name: "m"}, unknown)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"name":"m","Untagged":0,"more":"x","other":{"a":[1,2]}}`; string(out) != want {
		t.Errorf("Marshal = %s, want %s", out, want)
	}

	if unknown, err := Unknown([]byte(`{"name":"n"}`), reflect.TypeFor[outer]()); err != nil || unknown != nil {
		t.Errorf("Unknown of known members = %v, %v; want nil", unknown, err)
	}
	type empty struct{}
	if out, err := Marshal(empty{}, map[string]json.RawMessage{"a": json.RawMessage(`1`)}); err != nil || string(out) != `{"a":1}` {
		t.Errorf("Marshal of an empty struct = %s, %v", out, err)
	}
	if out, err := Marshal(outer{Name: "m"}, nil); err != nil || string(out) != `{"name":"m","Untagged":0}` {
		t.Errorf("Marshal without extra = %s, %v", out, err)
	}
}

func overlayed(t *testing.T, object string, v any) string {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(object), &members); err != nil {
		t.Fatal(err)
	}
	out, err := Overlay(members, v)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestOverlay(t *testing.T) {
	on := true
	for _, tc := range []struct {
		name, object string
		v            outer
		want         string
	}{
		{
			"members it has a field for take its value or go",
			`{"name":"old","at":"2026-01-02T03:04:05Z","other":1}`, outer{Untagged: 2, private: "p"},
			`{"Untagged":2,"other":1}`,
		},
		{
			"a nested object holding only known members is written as the struct writes it",
			`{"inner":{"mode":"a","enabled":false}}`, outer{Inner: &inner{Enabled: &on, Mode: "b", Required: true, hidden: true}},
			`{"Untagged":0,"inner":{"required":true,"enabled":true,"mode":"b"}}`,
		},
		{
			"a nested object keeps what it holds that the struct has no field for",
			`{"inner":{"mode":"a","other":[1]}}`, outer{Inner: &inner{Mode: "b"}},
			`{"Untagged":0,"inner":{"mode":"b","other":[1]}}`,
		},
		{
			"a cleared nested object keeps only what the struct has no field for",
			`{"inner":{"mode":"a","required":true,"other":[1]}}`, outer{},
			`{"Untagged":0,"inner":{"other":[1]}}`,
		},
		{
			"a cleared nested object holding nothing else goes",
			`{"inner":{"mode":"a"}}`, outer{},
			`{"Untagged":0}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := overlayed(t, tc.object, tc.v); got != tc.want {
				t.Errorf("Overlay = %s, want %s", got, tc.want)
			}
		})
	}
}

// encoding/json fills a field from a member whose name differs only in case, so that member is the field's, not unknown.
func TestAMemberDifferingOnlyInCaseIsTheFieldItFills(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		want       []string
	}{
		{"alone", `{"NAME":"stale","Untagged":1}`, nil},
		{"beside an exact match", `{"name":"a","Name":"b","other":1}`, []string{"other"}},
		{"untagged field", `{"untagged":1,"Other":2}`, []string{"Other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unknown, err := Unknown([]byte(tc.data), reflect.TypeFor[outer]())
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(maps.Keys(unknown)); !slices.Equal(got, tc.want) {
				t.Errorf("Unknown = %v, want %v", got, tc.want)
			}
		})
	}

	for _, tc := range []struct {
		name, object string
		v            outer
		want         string
	}{
		{"alone", `{"NAME":"stale","other":1}`, outer{Name: "new"}, `{"Untagged":0,"name":"new","other":1}`},
		{"beside an exact match", `{"name":"a","Name":"b"}`, outer{Name: "new"}, `{"Untagged":0,"name":"new"}`},
		{"cleared", `{"Name":"stale"}`, outer{}, `{"Untagged":0}`},
		{
			"in a nested object", `{"inner":{"MODE":"a","enabled":true}}`, outer{Inner: &inner{Mode: "b"}},
			`{"Untagged":0,"inner":{"mode":"b"}}`,
		},
		{
			"in a nested object beside one it doesn't know", `{"inner":{"Mode":"a","mode":"c","Other":[1]}}`, outer{Inner: &inner{Mode: "b"}},
			`{"Untagged":0,"inner":{"Other":[1],"mode":"b"}}`,
		},
	} {
		t.Run("Overlay "+tc.name, func(t *testing.T) {
			if got := overlayed(t, tc.object, tc.v); got != tc.want {
				t.Errorf("Overlay = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestOverlayLeavesItsObjectAlone(t *testing.T) {
	object := map[string]json.RawMessage{"name": json.RawMessage(`"old"`), "other": json.RawMessage(`1`)}
	before := maps.Clone(object)
	if _, err := Overlay(object, outer{Name: "new"}); err != nil {
		t.Fatal(err)
	}
	if !maps.EqualFunc(object, before, slices.Equal) {
		t.Errorf("Overlay changed its object: %v", object)
	}
}
