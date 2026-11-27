package envutil

import (
	"reflect"
	"testing"
)

func TestLookupLastWinsAndFold(t *testing.T) {
	env := []string{"MALFORMED", "FOO=first", "foo=lower", "FOO=second", "EMPTY="}

	if got, ok := Lookup(env, "FOO"); !ok || got != "second" {
		t.Fatalf("Lookup(FOO) = %q, %v; want second, true", got, ok)
	}
	if got := LookupOrEmpty(env, "FOO"); got != "second" {
		t.Fatalf("LookupOrEmpty(FOO) = %q; want second", got)
	}
	if got, ok := Lookup(env, "EMPTY"); !ok || got != "" {
		t.Fatalf("Lookup(EMPTY) = %q, %v; want \"\", true", got, ok)
	}
	if _, ok := Lookup(env, "MALFORMED"); ok {
		t.Fatal("expected malformed entry without '=' to be ignored")
	}
	if _, ok := Lookup(env, "   "); ok {
		t.Fatal("expected empty key lookup to return false")
	}
	if got, ok := LookupFold(env, "Foo"); !ok || got != "second" {
		t.Fatalf("LookupFold(Foo) = %q, %v; want second, true", got, ok)
	}
	if got := LookupFoldOrEmpty([]string{"Path=/a", "PATH=/b"}, "path"); got != "/b" {
		t.Fatalf("LookupFoldOrEmpty(path) = %q; want /b", got)
	}
}

func TestUpsertExactAndFold(t *testing.T) {
	orig := []string{"A=1", "a=lower", "A=2", "B=3"}
	got := Upsert(orig, "A", "updated")
	want := []string{"A=updated", "a=lower", "B=3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Upsert = %v, want %v", got, want)
	}
	if got := Upsert(got, "C", "4"); !reflect.DeepEqual(got, []string{"A=updated", "a=lower", "B=3", "C=4"}) {
		t.Fatalf("Upsert append = %v", got)
	}
	gotFold := UpsertFold(orig, "a", "folded")
	wantFold := []string{"a=folded", "B=3"}
	if !reflect.DeepEqual(gotFold, wantFold) {
		t.Fatalf("UpsertFold = %v, want %v", gotFold, wantFold)
	}
	// Input slice must not be mutated in place.
	if !reflect.DeepEqual(orig, []string{"A=1", "a=lower", "A=2", "B=3"}) {
		t.Fatalf("orig slice mutated: %v", orig)
	}
}

func TestRemoveExactAndFold(t *testing.T) {
	orig := []string{"KEEP=1", "FOO=2", "foo=3", "BAR=4"}
	if got := Remove(orig, "FOO", ""); !reflect.DeepEqual(got, []string{"KEEP=1", "foo=3", "BAR=4"}) {
		t.Fatalf("Remove = %v", got)
	}
	if got := RemoveFold(orig, "foo", "bar"); !reflect.DeepEqual(got, []string{"KEEP=1"}) {
		t.Fatalf("RemoveFold = %v", got)
	}
	if got := Remove(nil, "FOO"); got != nil {
		t.Fatalf("Remove(nil) = %v, want nil", got)
	}
}

func TestToMap(t *testing.T) {
	m := ToMap([]string{"BAD", "K=1", "K=2", "E="})
	want := map[string]string{"K": "2", "E": ""}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("ToMap = %v, want %v", m, want)
	}
}
