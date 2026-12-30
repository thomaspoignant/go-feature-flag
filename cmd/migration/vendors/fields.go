package vendors

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
)

// Field is a field of a JSON object, with its text.
type Field struct {
	Name string
	Text json.RawMessage
}

// Fields reads the fields of an object in their order. The last of two fields with the same name wins.
func Fields(raw []byte) ([]Field, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.Join(err, errors.New("the document is not an object"))
	}
	var out []Field
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name, _ := t.(string)
		s := Field{Name: name}
		if err := dec.Decode(&s.Text); err != nil {
			return nil, err
		}
		if i := slices.IndexFunc(out, func(o Field) bool { return o.Name == name }); i >= 0 {
			out[i].Text = s.Text
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

// WriteFields writes an object. The text of the fields must be valid JSON.
func WriteFields(list []Field) ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, s := range list {
		if i > 0 {
			out.WriteByte(',')
		}
		name, err := json.Marshal(s.Name)
		if err != nil {
			return nil, err
		}
		out.Write(name)
		out.WriteByte(':')
		out.Write(s.Text)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

// FieldText gives the text of a field, nil when there is none.
func FieldText(list []Field, name string) json.RawMessage {
	for _, s := range list {
		if s.Name == name {
			return s.Text
		}
	}
	return nil
}

// HasField tells if a field is present, even null.
func HasField(list []Field, name string) bool {
	return slices.ContainsFunc(list, func(s Field) bool { return s.Name == name })
}
