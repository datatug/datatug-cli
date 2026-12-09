// Package jsoncompat preserves datatug-cli's existing JSON contracts using
// encoding/json/v2 with v1 compatibility options. It is internal and does not
// introduce public types.
package jsoncompat

import (
	"bytes"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"reflect"
	"strings"
)

type RawMessage = jsonv1.RawMessage
type Number = jsonv1.Number
type Delim = jsonv1.Delim
type Token = jsonv1.Token
type SyntaxError = jsonv1.SyntaxError
type UnmarshalTypeError = jsonv1.UnmarshalTypeError
type Unmarshaler = jsonv1.Unmarshaler

func Marshal(value any) ([]byte, error) { return jsonv2.Marshal(value, jsonv1.DefaultOptionsV1()) }

func MarshalIndent(value any, prefix, indent string) ([]byte, error) {
	return jsonv2.Marshal(value, jsonv1.DefaultOptionsV1(), jsontext.WithIndentPrefix(prefix), jsontext.WithIndent(indent))
}

func Unmarshal(raw []byte, value any) error {
	return jsonv2.Unmarshal(raw, value, jsonv1.DefaultOptionsV1())
}

func Valid(raw []byte) bool { return jsontext.Value(raw).IsValid(jsonv1.DefaultOptionsV1()) }

func Compact(dst *bytes.Buffer, src []byte) error {
	b, err := jsontext.AppendFormat(dst.AvailableBuffer(), src,
		jsonv1.DefaultOptionsV1(),
		jsontext.EscapeForHTML(false),
		jsontext.EscapeForJS(false),
		jsontext.AllowDuplicateNames(true),
		jsontext.AllowInvalidUTF8(true),
		jsontext.PreserveRawStrings(true),
	)
	if err != nil {
		return jsonv2.Unmarshal(src, new(RawMessage), jsonv1.DefaultOptionsV1())
	}
	dst.Write(b)
	return nil
}

func sanitizeIndent(prefix, indent string) (safePrefix, safeIndent string, nonWhitespace bool) {
	if strings.Trim(prefix, " \t") == "" && strings.Trim(indent, " \t") == "" {
		return prefix, indent, false
	}
	return strings.Repeat(" ", len(prefix)), strings.Repeat(" ", len(indent)), true
}

func restoreIndent(b []byte, prefix, indent string) {
	for i := bytes.IndexByte(b, '\n'); i >= 0; i = bytes.IndexByte(b, '\n') {
		b = b[i+1:]
		n := len(b) - len(bytes.TrimLeft(b, " "))
		spaces := b[:n]
		spaces = spaces[copy(spaces, prefix):]
		for len(spaces) > 0 {
			spaces = spaces[copy(spaces, indent):]
		}
		b = b[n:]
	}
}

func Indent(dst *bytes.Buffer, src []byte, prefix, indent string) error {
	safePrefix, safeIndent, restore := sanitizeIndent(prefix, indent)
	b, err := jsontext.AppendFormat(dst.AvailableBuffer(), src,
		jsonv1.DefaultOptionsV1(),
		jsontext.EscapeForHTML(false),
		jsontext.EscapeForJS(false),
		jsontext.AllowDuplicateNames(true),
		jsontext.AllowInvalidUTF8(true),
		jsontext.PreserveRawStrings(true),
		jsontext.Multiline(true),
		jsontext.WithIndentPrefix(safePrefix),
		jsontext.WithIndent(safeIndent),
	)
	if err != nil {
		return jsonv2.Unmarshal(src, new(RawMessage), jsonv1.DefaultOptionsV1())
	}
	if restore {
		restoreIndent(b, prefix, indent)
	}
	if n := len(src) - len(bytes.TrimRight(src, " \n\r\t")); n > 0 {
		b = append(b, src[len(src)-n:]...)
	}
	dst.Write(b)
	return nil
}

var rawNumbers = jsonv2.WithUnmarshalers(jsonv2.UnmarshalFromFunc(unmarshalNumber))

func unmarshalNumber(d *jsontext.Decoder, v *any) error {
	if d.PeekKind() != '0' {
		return errors.ErrUnsupported
	}
	token, err := d.ReadToken()
	if err != nil {
		return err
	}
	*v = Number(token.String())
	return nil
}

type Decoder struct {
	dec            *jsontext.Decoder
	number, strict bool
	err            error
}

func NewDecoder(r io.Reader) *Decoder {
	if _, ok := r.(*bytes.Buffer); ok {
		r = struct{ io.Reader }{r}
	}
	return &Decoder{dec: jsontext.NewDecoder(r, jsonv1.DefaultOptionsV1())}
}

func (d *Decoder) UseNumber()             { d.number = true }
func (d *Decoder) DisallowUnknownFields() { d.strict = true }

func (d *Decoder) options() jsonv2.Options {
	opts := jsonv1.DefaultOptionsV1()
	if d.number {
		opts = jsonv2.JoinOptions(opts, rawNumbers)
	}
	if d.strict {
		opts = jsonv2.JoinOptions(opts, jsonv2.RejectUnknownMembers(true))
	}
	return opts
}

func (d *Decoder) Decode(value any) error {
	if d.err != nil {
		return d.err
	}
	raw, err := d.dec.ReadValue()
	if err != nil {
		var syntax *jsontext.SyntacticError
		if errors.As(err, &syntax) && syntax.Err == io.ErrUnexpectedEOF {
			d.err = io.ErrUnexpectedEOF
			return d.err
		}
		var discard RawMessage
		d.err = jsonv2.UnmarshalDecode(d.dec, &discard, jsonv1.DefaultOptionsV1())
		return d.err
	}
	return jsonv2.Unmarshal(raw, value, d.options())
}

func (d *Decoder) More() bool {
	kind := d.dec.PeekKind()
	if kind != 0 {
		return kind != '}' && kind != ']'
	}
	if d.err == nil {
		var discard RawMessage
		d.err = jsonv2.UnmarshalDecode(d.dec, &discard, jsonv1.DefaultOptionsV1())
	}
	return d.err != io.EOF
}

func (d *Decoder) Token() (Token, error) {
	if d.err != nil {
		return nil, d.err
	}
	token, err := d.dec.ReadToken()
	if err != nil {
		var syntax *jsontext.SyntacticError
		if errors.As(err, &syntax) && errors.Is(err, io.ErrUnexpectedEOF) {
			if len(bytes.Trim(d.dec.UnreadBuffer(), " \t\r\n,:")) == 0 {
				return nil, io.EOF
			}
			return nil, io.ErrUnexpectedEOF
		}
		var discard RawMessage
		return nil, jsonv2.UnmarshalDecode(d.dec, &discard, jsonv1.DefaultOptionsV1())
	}
	switch token.Kind() {
	case '{', '}', '[', ']':
		return Delim(token.Kind()), nil
	case '"':
		return token.String(), nil
	case '0':
		if d.number {
			return Number(token.String()), nil
		}
		value, err := token.Float()
		if err != nil {
			return nil, &jsonv1.UnmarshalTypeError{Value: "number " + token.String(), Type: reflect.TypeFor[float64](), Offset: d.dec.InputOffset()}
		}
		return value, nil
	case 't':
		return true, nil
	case 'f':
		return false, nil
	default:
		return nil, nil
	}
}

type Encoder struct {
	writer         io.Writer
	prefix, indent string
	escapeHTML     bool
	err            error
}

func NewEncoder(w io.Writer) *Encoder {
	return &Encoder{writer: w, escapeHTML: true}
}

func (e *Encoder) SetIndent(prefix, indent string) {
	e.prefix = prefix
	e.indent = indent
}

func (e *Encoder) SetEscapeHTML(on bool) {
	e.escapeHTML = on
}

func (e *Encoder) Encode(value any) error {
	if e.err != nil {
		return e.err
	}
	opts := []jsonv2.Options{
		jsonv1.DefaultOptionsV1(),
		jsontext.EscapeForHTML(e.escapeHTML),
	}
	restore := false
	if e.prefix != "" || e.indent != "" {
		safePrefix, safeIndent, nonWS := sanitizeIndent(e.prefix, e.indent)
		restore = nonWS
		opts = append(opts, jsontext.WithIndentPrefix(safePrefix), jsontext.WithIndent(safeIndent))
	}
	data, err := jsonv2.Marshal(value, opts...)
	if err != nil {
		return err
	}
	if restore {
		restoreIndent(data, e.prefix, e.indent)
	}
	data = append(data, '\n')
	_, e.err = e.writer.Write(data)
	return e.err
}
