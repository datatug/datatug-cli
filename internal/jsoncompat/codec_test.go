package jsoncompat

import (
	"bytes"
	legacy "encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"strings"
	"testing"
)

var errReadFixture = errors.New("fixture read")
var errWriteFixture = errors.New("fixture write")

type badMarshal struct{}

func (badMarshal) MarshalJSON() ([]byte, error) { return nil, errWriteFixture }

type oneRead struct {
	data string
	err  error
}

func (r *oneRead) Read(p []byte) (int, error) {
	if r.data == "" {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	if r.data == "" {
		return n, r.err
	}
	return n, nil
}

type countWriter struct {
	bytes.Buffer
	calls int
	mode  string
}

func (w *countWriter) Write(p []byte) (int, error) {
	w.calls++
	switch w.mode {
	case "error":
		return 0, errWriteFixture
	case "short":
		return w.Buffer.Write(p[:len(p)/2])
	default:
		return w.Buffer.Write(p)
	}
}

type decoder interface {
	Token() (legacy.Token, error)
	More() bool
	Decode(any) error
	UseNumber()
	DisallowUnknownFields()
}

type event struct {
	Value any
	Error error
	More  bool
}

func tokenTrace(d decoder) []event {
	out := []event{}
	for range 200 {
		v, e := d.Token()
		out = append(out, event{v, e, d.More()})
		if e != nil {
			break
		}
	}
	return out
}

func mixedTrace(d decoder) []event {
	out := []event{}
	v, e := d.Token()
	out = append(out, event{v, e, false})
	if e != nil {
		return out
	}
	for range 100 {
		if !d.More() {
			break
		}
		v, e = d.Token()
		out = append(out, event{v, e, false})
		if e != nil {
			return out
		}
		var val any
		e = d.Decode(&val)
		out = append(out, event{val, e, false})
		if e != nil {
			return out
		}
	}
	v, e = d.Token()
	out = append(out, event{v, e, false})
	return out
}

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if a, ok := got.([]event); ok {
		b := want.([]event)
		if len(a) != len(b) {
			t.Fatalf("%s events %d want %d", what, len(a), len(b))
		}
		for i := range a {
			same(t, fmt.Sprintf("%s event%d value", what, i), a[i].Value, b[i].Value)
			same(t, fmt.Sprintf("%s event%d error", what, i), a[i].Error, b[i].Error)
			same(t, fmt.Sprintf("%s event%d More", what, i), a[i].More, b[i].More)
		}
		return
	}
	if a, ok := got.(error); ok {
		b, bok := want.(error)
		if !bok || reflect.TypeOf(a) != reflect.TypeOf(b) || a.Error() != b.Error() {
			t.Fatalf("%s: error %T:%v want %T:%v", what, a, a, b, b)
		}
		for _, sentinel := range []error{errReadFixture, errWriteFixture, io.EOF, io.ErrUnexpectedEOF, io.ErrClosedPipe} {
			if errors.Is(a, sentinel) != errors.Is(b, sentinel) {
				t.Fatalf("%s changed error unwrap for %v", what, sentinel)
			}
		}
		switch x := a.(type) {
		case *legacy.SyntaxError:
			if x.Offset != b.(*legacy.SyntaxError).Offset {
				t.Fatalf("%s offset %d want %d", what, x.Offset, b.(*legacy.SyntaxError).Offset)
			}
		case *legacy.UnmarshalTypeError:
			y := b.(*legacy.UnmarshalTypeError)
			if x.Value != y.Value || x.Type != y.Type || x.Offset != y.Offset || x.Struct != y.Struct || x.Field != y.Field {
				t.Fatalf("%s typed error %#v want %#v", what, x, y)
			}
		case *legacy.UnsupportedValueError:
			y := b.(*legacy.UnsupportedValueError)
			if x.Str != y.Str || x.Value.IsValid() != y.Value.IsValid() {
				t.Fatalf("%s value error validity: got %#v want %#v", what, x, y)
			}
			if x.Value.IsValid() {
				if x.Value.Type() != y.Value.Type() || x.Value.CanInterface() != y.Value.CanInterface() {
					t.Fatalf("%s value error type: got %#v want %#v", what, x, y)
				}
				if x.Value.CanInterface() && fmt.Sprint(x.Value.Interface()) != fmt.Sprint(y.Value.Interface()) {
					t.Fatalf("%s value error payload: got %#v want %#v", what, x, y)
				}
			}
		}
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %#v want %#v", what, got, want)
	}
}

func TestMigrationDecoderOracle(t *testing.T) {
	t.Parallel()
	inputs := []string{"", " ", "null", "true", "false", "[}", `{"x":]`, `{"x":1]`, `{"x":{} ,`, `{"x":"` + string([]byte{255}) + `"}`, `{"x":"\ud800"}`, `{"x":1,"x":2}`, `{"x":1,"\u0078":2}`, `{"x":9007199254740993,"nested":[1.25,1e9999,null]}`, `1e9999`, `{} [] tail`}
	doc := `{"s":"é😀","n":9007199254740993,"v":[{},true,null,1.2300e4]}`
	for i := 0; i <= len(doc); i++ {
		inputs = append(inputs, doc[:i])
	}
	for _, raw := range inputs {
		for _, number := range []bool{false, true} {
			old := legacy.NewDecoder(strings.NewReader(raw))
			got := NewDecoder(strings.NewReader(raw))
			if number {
				old.UseNumber()
				got.UseNumber()
			}
			same(t, fmt.Sprintf("token %q number=%v", raw, number), tokenTrace(got), tokenTrace(old))
			old = legacy.NewDecoder(strings.NewReader(raw))
			got = NewDecoder(strings.NewReader(raw))
			if number {
				old.UseNumber()
				got.UseNumber()
			}
			same(t, fmt.Sprintf("mixed %q number=%v", raw, number), mixedTrace(got), mixedTrace(old))
		}
	}
	for _, raw := range inputs {
		old := legacy.NewDecoder(strings.NewReader(raw))
		got := NewDecoder(strings.NewReader(raw))
		for range 200 {
			a, ae := got.Token()
			b, be := old.Token()
			same(t, "direct token value "+raw, a, b)
			same(t, "direct token error "+raw, ae, be)
			if ae != nil {
				break
			}
		}
	}
	for _, raw := range []string{"", `{`, `1`, `"x`} {
		for _, re := range []error{errReadFixture, io.ErrUnexpectedEOF, fmt.Errorf("wrapped: %w", io.ErrUnexpectedEOF)} {
			got := NewDecoder(&oneRead{raw, re})
			a, ae := got.Token()
			var value any
			wantErr := re
			if raw == "{" {
				value, wantErr = legacy.Delim('{'), nil
			}
			what := fmt.Sprintf("reader token raw=%q readErr=%v", raw, re)
			same(t, what+" value", a, value)
			same(t, what+" error", ae, wantErr)
			if ae != wantErr {
				t.Fatalf("%s changed reader error identity: got %p want %p", what, ae, wantErr)
			}
		}
	}
	for _, raw := range []string{"", `{`, `{"x":`, `{"x":{} ,`, `{"x":]`, `1`} {
		for _, re := range []error{io.EOF, errReadFixture, io.ErrUnexpectedEOF, fmt.Errorf("wrapped: %w", io.ErrUnexpectedEOF)} {
			got := NewDecoder(&oneRead{raw, re})
			what := fmt.Sprintf("reader after More raw=%q readErr=%v", raw, re)
			same(t, what+" More", got.More(), raw != "" || re != io.EOF)
			a, ae := got.Token()
			var value any
			wantErr := re
			if strings.HasPrefix(raw, "{") {
				value, wantErr = legacy.Delim('{'), nil
			} else if raw == "1" && re == io.EOF {
				value, wantErr = float64(1), nil
			}
			same(t, what+" value", a, value)
			same(t, what+" error", ae, wantErr)
			if ae != wantErr {
				t.Fatalf("%s changed reader error identity: got %p want %p", what, ae, wantErr)
			}
		}
	}
	for _, raw := range []string{`{"other":1,"Count":2}`, `{"NAME":"x","Count":2}`, `{"Name":"x","Count":2,"other":1}`, `{"Count":1.5}`, `{"Count":1} {}x`, `{"Count":null}`, `{"Count":2,"Count":3}`} {
		old := legacy.NewDecoder(strings.NewReader(raw))
		got := NewDecoder(strings.NewReader(raw))
		old.DisallowUnknownFields()
		got.DisallowUnknownFields()
		var a, b struct {
			Name  string
			Count int
		}
		ae := got.Decode(&a)
		be := old.Decode(&b)
		same(t, raw, a, b)
		same(t, raw+" error", ae, be)
		var ta, tb struct{}
		same(t, raw+" trailing", got.Decode(&ta), old.Decode(&tb))
	}
	for _, raw := range []string{"", `{`, `{}`, `1e9999`, `{"x":1}`} {
		for _, readErr := range []error{io.EOF, errReadFixture, io.ErrClosedPipe} {
			old := legacy.NewDecoder(&oneRead{raw, readErr})
			got := NewDecoder(&oneRead{raw, readErr})
			var a, b any
			ae := got.Decode(&a)
			be := old.Decode(&b)
			same(t, "reader value", a, b)
			same(t, "reader error", ae, be)
			same(t, "reader second", got.Decode(&a), old.Decode(&b))
		}
	}
}

func TestMigrationMarshalOracle(t *testing.T) {
	t.Parallel()
	values := []any{string([]byte{255}), "<>&\u2028\u2029", RawMessage(`{"x":1,"x":2}`), RawMessage(`null`), RawMessage(`"` + string([]byte{255}) + `"`), nil, []string(nil), []string{}, map[string]any{"z": nil, "a": "<>&\u2028\u2029", "raw": RawMessage(` {"n":9007199254740993} `), "number": Number("1.2300e4")}, struct {
		A string
		Z float64
	}{strings.Repeat("x", 70000), math.Inf(1)}, badMarshal{}, map[string]any{"bad": make(chan int)}, strings.Repeat("x", 70000)}
	for _, v := range values {
		a, ae := Marshal(v)
		b, be := legacy.Marshal(v)
		same(t, "marshal bytes", a, b)
		same(t, "marshal error", ae, be)
		a, ae = MarshalIndent(v, "", "  ")
		b, be = legacy.MarshalIndent(v, "", "  ")
		same(t, "indent bytes", a, b)
		same(t, "indent error", ae, be)
		for _, mode := range []string{"ok", "short", "error"} {
			for _, indent := range []string{"", "  ", "x"} {
				for _, escapeHTML := range []bool{true, false} {
					wa := &countWriter{mode: mode}
					wb := &countWriter{mode: mode}
					aenc := NewEncoder(wa)
					benc := legacy.NewEncoder(wb)
					aenc.SetEscapeHTML(escapeHTML)
					benc.SetEscapeHTML(escapeHTML)
					aenc.SetIndent("", indent)
					benc.SetIndent("", indent)
					ae = aenc.Encode(v)
					be = benc.Encode(v)
					same(t, "write bytes", wa.Bytes(), wb.Bytes())
					same(t, "write count", wa.calls, wb.calls)
					same(t, "write error", ae, be)
					same(t, "second encode", aenc.Encode(nil), benc.Encode(nil))
					same(t, "second count", wa.calls, wb.calls)
				}
			}
		}
	}
	for _, raw := range []string{`null`, `{"x":1,"x":2}`, `{"x":"` + string([]byte{255}) + `"}`, `{"x":"\ud800"}`, `{}`, `{} {}`, `1e9999`, `{"x":`} {
		same(t, "valid "+raw, Valid([]byte(raw)), legacy.Valid([]byte(raw)))
		var a, b any
		ae := Unmarshal([]byte(raw), &a)
		be := legacy.Unmarshal([]byte(raw), &b)
		same(t, "unmarshal value", a, b)
		same(t, "unmarshal error", ae, be)
	}
}

func TestMigrationCompactIndentOracle(t *testing.T) {
	t.Parallel()
	cases := []string{
		`{"a":1,"b":"<x>&y","empty":[]}`,
		" { \"a\" : 1 , \"b\" : [ 2 , 3 ], \"c\": {} } \n\t ",
		`{"x":1,"x":2}`,
		`{"x":"` + string([]byte{255}) + `"}`,
		`{bad`,
		"",
		`{"a":1}` + "\n" + `{"b":2}`,
	}
	for _, raw := range cases {
		var gotC, wantC bytes.Buffer
		gotC.WriteString("PRE:")
		wantC.WriteString("PRE:")
		ge := Compact(&gotC, []byte(raw))
		we := legacy.Compact(&wantC, []byte(raw))
		same(t, fmt.Sprintf("compact %q bytes", raw), gotC.String(), wantC.String())
		same(t, fmt.Sprintf("compact %q error", raw), ge, we)

		var gotI, wantI bytes.Buffer
		gotI.WriteString("PRE:")
		wantI.WriteString("PRE:")
		gie := Indent(&gotI, []byte(raw), "\t", "  ")
		wie := legacy.Indent(&wantI, []byte(raw), "\t", "  ")
		same(t, fmt.Sprintf("indent %q bytes", raw), gotI.String(), wantI.String())
		same(t, fmt.Sprintf("indent %q error", raw), gie, wie)

		var gotCustom, wantCustom bytes.Buffer
		gotCustom.WriteString("PRE:")
		wantCustom.WriteString("PRE:")
		gce := Indent(&gotCustom, []byte(raw), ">", "x")
		wce := legacy.Indent(&wantCustom, []byte(raw), ">", "x")
		same(t, fmt.Sprintf("custom indent %q bytes", raw), gotCustom.String(), wantCustom.String())
		same(t, fmt.Sprintf("custom indent %q error", raw), gce, wce)
	}
}

func TestMigrationMutableBufferAndCallbackFailure(t *testing.T) {
	t.Parallel()
	a, b := bytes.NewBufferString("{} "), bytes.NewBufferString("{} ")
	got, want := NewDecoder(a), legacy.NewDecoder(b)
	var gv, wv any
	same(t, "buffer first error", got.Decode(&gv), want.Decode(&wv))
	same(t, "buffer first value", gv, wv)
	_, _ = a.WriteString("[]")
	_, _ = b.WriteString("[]")
	same(t, "buffer append error", got.Decode(&gv), want.Decode(&wv))
	same(t, "buffer append value", gv, wv)
	var value any = "unchanged"
	err := unmarshalNumber(jsontext.NewDecoder(strings.NewReader("1e")), &value)
	if !errors.Is(err, io.ErrUnexpectedEOF) || value != "unchanged" {
		t.Fatalf("number callback lost read failure or mutated target: %v/%#v", err, value)
	}
}

func TestMigrationDecodeReaderErrorIdentity(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", `{`, `{"x":`, `{"x":"partial`} {
		for _, readErr := range []error{io.EOF, errReadFixture, io.ErrUnexpectedEOF, fmt.Errorf("wrapped: %w", io.ErrUnexpectedEOF), fmt.Errorf("wrapped: %w", io.ErrClosedPipe)} {
			t.Run(fmt.Sprintf("%q/%v", raw, readErr), func(t *testing.T) {
				t.Parallel()
				old := legacy.NewDecoder(&oneRead{raw, readErr})
				got := NewDecoder(&oneRead{raw, readErr})
				var a, b any = "unchanged", "unchanged"
				ae, be := got.Decode(&a), old.Decode(&b)
				same(t, "reader Decode value", a, b)
				same(t, "reader Decode error", ae, be)
				if readErr != io.EOF && ae != readErr {
					t.Fatalf("reader error identity changed: got %T:%v want %T:%v", ae, ae, readErr, readErr)
				}
				second := got.Decode(&a)
				same(t, "reader repeated Decode error", second, old.Decode(&b))
				if second != ae {
					t.Fatal("reader failure did not latch exact error identity")
				}
			})
		}
	}
}
