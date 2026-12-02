package jsoncompat

import (
	"bytes"
	jsonv1 "encoding/json"
	"errors"
	"io"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

type recordingWriter struct {
	data  []byte
	calls int
	short bool
	err   error
}

func (w *recordingWriter) Write(data []byte) (int, error) {
	w.calls++
	w.data = append(w.data, data...)
	if w.short {
		return 1, w.err
	}
	return len(data), w.err
}

func TestCoreJSONEncodeBytesWritesAndErrorsMatchLegacy(t *testing.T) {
	t.Parallel()
	type tagged struct {
		Time  time.Time  `json:"time"`
		Empty []string   `json:"empty,omitempty"`
		Nil   []string   `json:"nil"`
		Raw   RawMessage `json:"raw"`
	}
	values := []any{nil, []string(nil), []string{}, map[string]any(nil), map[string]any{}, map[string]any{"z": nil, "a": "<>&\u2028\u2029\xff", "n": Number("9007199254740993")}, tagged{Time: time.Date(2026, 1, 2, 3, 4, 5, 123, time.FixedZone("test", 3600)), Raw: RawMessage("{ \"x\" : \"\\u0061\",\"x\":2 }")}, math.NaN(), make(chan int), RawMessage(`{`)}
	sentinel := errors.New("write failed")
	for _, value := range values {
		for _, indent := range []bool{false, true} {
			for _, mode := range []recordingWriter{{}, {short: true}, {err: sentinel}, {short: true, err: sentinel}} {
				old, got := mode, mode
				encoder := jsonv1.NewEncoder(&old)
				if indent {
					encoder.SetIndent("", "  ")
				}
				wantErr := encoder.Encode(value)
				var gotErr error
				if indent {
					gotErr = EncodeIndent(&got, value)
				} else {
					gotErr = Encode(&got, value)
				}
				if !reflect.DeepEqual(got, old) || !sameError(gotErr, wantErr) {
					t.Fatalf("%T indent=%v: writes %#v/%#v errors %#v/%#v", value, indent, got, old, gotErr, wantErr)
				}
			}
		}
		want, wantErr := jsonv1.MarshalIndent(value, "", "  ")
		got, gotErr := MarshalIndent(value)
		if !bytes.Equal(got, want) || !sameError(gotErr, wantErr) {
			t.Fatalf("indent %T got %q %v want %q %v", value, got, gotErr, want, wantErr)
		}
	}
}

func TestCoreJSONDecodeWholeValueSemanticsMatchLegacy(t *testing.T) {
	t.Parallel()
	type target struct {
		Name   string
		Values []int
		Nested map[string]int
		At     time.Time
	}
	for _, data := range []string{`null`, `{}`, `{"NAME":"first","name":"last","values":[],"nested":null}`, `{"Values":null,"Nested":{},"At":"2026-01-02T03:04:05Z"}`, `{"Values":[1,"bad",3],"Name":"after"}`, `{"Name":"\ud800\xff"}`, `{"Name":`, `[]`, `{} true`, `{"a":1,}`} {
		old, got := target{Name: "seed", Values: []int{8}, Nested: map[string]int{"seed": 1}}, target{Name: "seed", Values: []int{8}, Nested: map[string]int{"seed": 1}}
		wantErr := jsonv1.Unmarshal([]byte(data), &old)
		gotErr := Unmarshal([]byte(data), &got)
		if !reflect.DeepEqual(got, old) || !sameError(gotErr, wantErr) {
			t.Fatalf("%q got %#v %v want %#v %v", data, got, gotErr, old, wantErr)
		}
	}
	// An HTTP caller reads exactly one value, accepting even malformed trailing data.
	for _, data := range []string{`{} {`, `[] true`, `null false`, `{"name":"ok"}garbage`, `42 false`, `"hello" false`, `true false`} {
		var old, got any
		wantErr := jsonv1.NewDecoder(strings.NewReader(data)).Decode(&old)
		gotErr := Decode(strings.NewReader(data), &got)
		if !reflect.DeepEqual(got, old) || !sameError(gotErr, wantErr) {
			t.Fatalf("first %q got %#v %v want %#v %v", data, got, gotErr, old, wantErr)
		}
	}
}

var _ jsonv1.RawMessage = RawMessage(nil)
var _ jsonv1.Number = Number("")
var _ io.Writer = (*recordingWriter)(nil)

func sameError(got, want error) bool {
	if got == nil || want == nil {
		return got == want
	}
	if reflect.TypeOf(got) != reflect.TypeOf(want) || got.Error() != want.Error() {
		return false
	}
	if g, ok := got.(*jsonv1.UnsupportedValueError); ok {
		w := want.(*jsonv1.UnsupportedValueError)
		if g.Str != w.Str || g.Value.IsValid() != w.Value.IsValid() {
			return false
		}
		// Go 1.27.0 can report an unsupported value without a reflected
		// payload. Inspect validity before Type, Kind or Interface.
		if !g.Value.IsValid() {
			return true
		}
		if g.Value.Type() != w.Value.Type() || g.Value.Kind() != w.Value.Kind() || g.Value.CanInterface() != w.Value.CanInterface() {
			return false
		}
		if !g.Value.CanInterface() {
			return reflect.DeepEqual(g.Value, w.Value)
		}
		if g.Value.Kind() == reflect.Float64 && math.IsNaN(g.Value.Float()) && math.IsNaN(w.Value.Float()) {
			return true
		}
		return reflect.DeepEqual(g.Value.Interface(), w.Value.Interface())
	}
	return reflect.DeepEqual(got, want)
}

func TestCoreJSONUnsupportedErrorComparisonRetainsPayload(t *testing.T) {
	t.Parallel()
	unsupported := func(value reflect.Value) error {
		return &jsonv1.UnsupportedValueError{Value: value, Str: "same error text"}
	}
	for _, tc := range []struct {
		name      string
		got, want reflect.Value
		equal     bool
	}{
		{"missing payload", reflect.Value{}, reflect.Value{}, true},
		{"one missing payload", reflect.Value{}, reflect.ValueOf(1.0), false},
		{"same payload", reflect.ValueOf(1.0), reflect.ValueOf(1.0), true},
		{"different payload", reflect.ValueOf(1.0), reflect.ValueOf(2.0), false},
		{"different type", reflect.ValueOf(float32(1)), reflect.ValueOf(float64(1)), false},
		{"NaN payload", reflect.ValueOf(math.NaN()), reflect.ValueOf(math.NaN()), true},
		{"inaccessible payload", reflect.ValueOf(struct{ value int }{1}).Field(0), reflect.ValueOf(1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sameError(unsupported(tc.got), unsupported(tc.want)); got != tc.equal {
				t.Fatalf("equal=%v, want %v", got, tc.equal)
			}
		})
	}
}
