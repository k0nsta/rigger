package jsonkeys

import (
	"encoding/json"
	"testing"
)

func TestGetNestedAndEscapedPaths(t *testing.T) {
	data := []byte("{ \"nested\" : {\"a.b\": {\"v\\\"x\": true} } }\n")
	tests := []struct {
		path string
		want string
	}{
		{`nested.a\.b`, `{"v\"x": true}`},
		{`nested.a\.b.v"x`, `true`},
	}
	for _, tt := range tests {
		got, found, err := Get(data, tt.path)
		if err != nil {
			t.Fatalf("Get(%q): %v", tt.path, err)
		}
		if !found {
			t.Fatalf("Get(%q): not found", tt.path)
		}
		if string(got) != tt.want {
			t.Errorf("Get(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

func TestGetMissingAndInvalid(t *testing.T) {
	if got, found, err := Get([]byte(`{"a":1}`), "b"); err != nil || found || got != nil {
		t.Fatalf("missing Get = (%q, %v, %v), want (nil, false, nil)", got, found, err)
	}
	for _, data := range [][]byte{[]byte(`{"a":`), []byte(`{"a":1} trailing`), []byte(`{} {}`)} {
		if _, _, err := Get(data, "a"); err == nil {
			t.Errorf("Get(%q) returned no error for invalid JSON", data)
		}
	}
}

func TestSetReplacesOnlyValueBytes(t *testing.T) {
	data := []byte("{\n  \"first\" : 1,\n  \"nested\": { \"model\" : \"old\", \"keep\": [1, 2] }\n}\n")
	got, err := Set(data, "nested.model", "longer value")
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("{\n  \"first\" : 1,\n  \"nested\": { \"model\" : \"longer value\", \"keep\": [1, 2] }\n}\n")
	if string(got) != string(want) {
		t.Fatalf("Set changed unrelated bytes:\n got: %s\nwant: %s", got, want)
	}
}

func TestSetAddsKeyAtEndOfObject(t *testing.T) {
	tests := []struct {
		name, input, path string
		value             any
		want              string
	}{
		{"empty", `{}`, "a", 2, `{"a": 2}`},
		{"inline", `{"a":1}`, "b", true, `{"a":1, "b": true}`},
		{"multiline", "{\n  \"a\": 1\n}\n", "b", "x", "{\n  \"a\": 1,\n  \"b\": \"x\"\n}\n"},
		{"escaped", `{"nested":{"a.b":1}}`, `nested.a\.b`, 3, `{"nested":{"a.b":3}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Set([]byte(tt.input), tt.path, tt.value)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Fatalf("Set = %s, want %s", got, tt.want)
			}
			if !json.Valid(got) {
				t.Fatalf("Set produced invalid JSON: %s", got)
			}
		})
	}
}

func TestSetRejectsMissingParentAndInvalidInput(t *testing.T) {
	if _, err := Set([]byte(`{}`), "a.b", 1); err == nil {
		t.Fatal("Set with a missing parent returned no error")
	}
	if _, err := Set([]byte(`{"a":`), "a", 1); err == nil {
		t.Fatal("Set on invalid JSON returned no error")
	}
	if _, err := Set([]byte(`{}`), "a", json.RawMessage(`not json`)); err == nil {
		t.Fatal("Set accepted an invalid JSON value")
	}
}

func TestDeletePreservesOtherBytes(t *testing.T) {
	data := []byte("{\n  \"a\" : 1,\n  \"nested\": {\"remove\": true, \"keep\" : 2},\n  \"c\": 3\n}\n")
	got, err := Delete(data, "nested.remove")
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("{\n  \"a\" : 1,\n  \"nested\": { \"keep\" : 2},\n  \"c\": 3\n}\n")
	if string(got) != string(want) {
		t.Fatalf("Delete changed unrelated bytes:\n got: %s\nwant: %s", got, want)
	}
}

func TestDeleteNonFinalMultilineMemberRemovesItsLine(t *testing.T) {
	data := []byte("{\n  \"a\": 1,\n  \"b\": 2\n}\n")
	got, err := Delete(data, "a")
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("{\n  \"b\": 2\n}\n")
	if string(got) != string(want) {
		t.Fatalf("Delete left a blank line or changed other bytes:\n got: %q\nwant: %q", got, want)
	}
}

func TestDeleteLastOnlyAndMissing(t *testing.T) {
	tests := []struct{ input, path, want string }{
		{`{"a":1,"b":2}`, "b", `{"a":1}`},
		{`{"a":1,"b":2}`, "a", `{"b":2}`},
		{"{ \"a\" : 1 }\n", "a", "{  }\n"},
		{`{"a":1}`, "missing", `{"a":1}`},
	}
	for _, tt := range tests {
		got, err := Delete([]byte(tt.input), tt.path)
		if err != nil {
			t.Fatalf("Delete(%q): %v", tt.path, err)
		}
		if string(got) != tt.want {
			t.Errorf("Delete(%q) = %q, want %q", tt.path, got, tt.want)
		}
		if !json.Valid(got) {
			t.Errorf("Delete(%q) produced invalid JSON: %s", tt.path, got)
		}
	}
}

func TestRejectsMalformedPaths(t *testing.T) {
	for _, path := range []string{"", ".a", "a.", "a..b", `a\q`} {
		if _, _, err := Get([]byte(`{}`), path); err == nil {
			t.Errorf("Get accepted malformed path %q", path)
		}
	}
}
