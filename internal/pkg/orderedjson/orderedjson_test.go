package orderedjson

import "testing"

func TestRoundTripKeepsKeyOrderAndNumbers(t *testing.T) {
	t.Helper()
	in := `{
  "zeta": 1.50,
  "alpha": {
    "b": [
      true,
      null,
      "x<y"
    ],
    "a": 12345678901234567890
  },
  "mid": "v"
}`
	value, err := Decode([]byte(in))
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	out, err := MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent() error = %v", err)
	}
	if string(out) != in {
		t.Fatalf("round trip =\n%s\nwant\n%s", out, in)
	}
}

func TestSetReplacesInPlaceAndAppendsNewKeys(t *testing.T) {
	t.Helper()
	value, err := Decode([]byte(`{"b":1,"a":2}`))
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	object := value.(*Object)
	object.Set("b", "x")
	object.Set("c", []any{})
	if got, ok := object.Get("b"); !ok || got != "x" {
		t.Fatalf("Get(b) = %v, %v", got, ok)
	}
	out, _ := MarshalIndent(object, "", "")
	if want := "{\n\"b\": \"x\",\n\"a\": 2,\n\"c\": []\n}"; string(out) != want {
		t.Fatalf("out = %q, want %q", out, want)
	}
}

func TestDecodeRejectsBadInput(t *testing.T) {
	t.Helper()
	for _, in := range []string{`{"a":`, `{"a":1} {}`, `[1,`} {
		if _, err := Decode([]byte(in)); err == nil {
			t.Fatalf("Decode(%q) error = nil", in)
		}
	}
	if _, err := Decode([]byte("  {\"a\": \"b\"}\n")); err != nil {
		t.Fatalf("Decode with surrounding space error = %v", err)
	}
}
