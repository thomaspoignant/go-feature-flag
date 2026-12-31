package growthbook

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// The envelope is what surrounds the flags in the document. Some applications read it themselves, without an SDK: its
// fields must be those of GrowthBook, in the same order. Only the date changes, with the flags.
const (
	extraEnvelope = "envelope"    // file: the names of the fields
	extraDate     = "dateUpdated" // file: the date given by GrowthBook
	extraOthers   = "otherFields" // file: the fields that are not flags nor what the flags use

	// jsonNull is the text of a null in a document.
	jsonNull = "null"

	fieldStatus   = "status"
	fieldFeatures = "features"
	fieldGroups   = "savedGroups"
	fieldBandits  = "contextualBandits"

	// dateFormat is the one of Date.toISOString in JavaScript.
	dateFormat = "2006-01-02T15:04:05.000Z07:00"
)

// envelope keeps the fields that surround the flags.
func (im *importer) envelope(raw []byte) error {
	list, err := vendors.Fields(raw)
	if err != nil {
		return err
	}
	names, others := []any{}, map[string]any{}
	for _, s := range list {
		names = append(names, s.Name)
		keep := false
		switch s.Name {
		case fieldFeatures:
		case fieldStatus:
			keep = string(s.Text) != "200"
		case extraDate:
			if text, ok := decode(s.Text).(string); ok {
				im.file.Extra[extraDate] = text
			} else {
				keep = true
			}
		case fieldGroups, fieldBandits:
			keep = !isObject(s.Text) // nothing was imported from it
		case extraExperiments, extraInterleaving:
			im.keepSection(im.file.Extra, s)
			if v := string(s.Text); v != jsonNull && v != "[]" && v != "{}" {
				im.warn(vendors.Warning{Message: fmt.Sprintf("%q are not feature flags: they are sent to the SDKs unchanged, "+
					"and are not evaluated by this service", s.Name)})
			}
		default:
			keep = true
			if plain := encryptedSections[s.Name]; plain != "" && vendors.HasField(list, plain) {
				im.warn(vendors.Warning{Message: fmt.Sprintf("%q: set decryptionKey in the configuration of the service, "+
					"or this part is sent in clear", s.Name)})
			}
		}
		if keep {
			im.keepSection(others, s)
		}
	}
	im.file.Extra[extraEnvelope] = names
	if len(others) > 0 {
		im.file.Extra[extraOthers] = others
	}
	return nil
}

func (im *importer) keepSection(into map[string]any, s vendors.Field) {
	v, err := flagfile.DecodeValue(s.Text)
	if err != nil {
		v = decode(s.Text)
	}
	into[s.Name] = v
	if text, keep := textToKeep(s.Text, false); keep {
		original, _ := im.file.Extra[extraOriginal].(map[string]any)
		if original == nil {
			original = map[string]any{}
			im.file.Extra[extraOriginal] = original
		}
		original[s.Name] = text
	}
}

// envelopeNames gives the fields of the document. A file without this list gets the usual ones.
func envelopeNames(file *flagfile.File) []string {
	list, _ := file.Extra[extraEnvelope].([]any)
	var names []string
	for _, v := range list {
		if name, ok := v.(string); ok && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		names = []string{fieldStatus, fieldFeatures, extraDate, fieldGroups}
	}
	if !slices.Contains(names, fieldFeatures) {
		names = append(names, fieldFeatures)
	}
	return names
}

// document puts the flags in their envelope. previous is what the SDKs have until now, nil if it is not known.
func document(file *flagfile.File, previous []byte) ([]byte, error) {
	used, err := renderSections(file)
	if err != nil {
		return nil, err
	}
	before, _ := vendors.Fields(previous) // none the first time
	names := envelopeNames(file)
	for _, name := range []string{fieldGroups, fieldBandits, extraExperiments, extraInterleaving} {
		// The SDKs keep the previous content of a field that disappears.
		if (len(used[name]) > 0 || vendors.HasField(before, name)) && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	others, _ := file.Extra[extraOthers].(map[string]any)
	texts, _ := file.Extra[extraOriginal].(map[string]any)
	out := make([]vendors.Field, 0, len(names))
	for _, name := range names {
		var v any
		other, isOther := others[name]
		switch {
		case name == extraDate:
			continue // below: it depends on what changed
		case name == extraExperiments || name == extraInterleaving:
			v = map[string]any{}
			if name == extraExperiments {
				v = []any{}
			}
			if kept, ok := file.Extra[name]; ok {
				v = restore(kept, texts[name], false)
			}
		case used[name] != nil && (!isOther || len(used[name]) > 0):
			v = used[name]
		case isOther:
			v = restore(other, texts[name], false)
		case name == fieldStatus:
			v = 200
		default:
			continue // removed from otherFields
		}
		text, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		out = append(out, vendors.Field{Name: name, Text: text})
	}
	if i := slices.Index(names, extraDate); i >= 0 {
		date, err := dateOf(file, before, out)
		if err != nil {
			return nil, err
		}
		out = slices.Insert(out, min(i, len(out)), vendors.Field{Name: extraDate, Text: date})
	}
	raw, err := vendors.WriteFields(out)
	if err != nil {
		return nil, err
	}
	if _, err := parseNative(raw); err != nil {
		return nil, fmt.Errorf("the SDKs cannot read these flags: %w", err)
	}
	return raw, nil
}

// dateOf gives the date of the document. The SDKs ignore a change with an older date, and the JS SDK also a change with
// the same one: it follows the time of the file, and is always after the date of the previous document.
func dateOf(file *flagfile.File, before, after []vendors.Field) (json.RawMessage, error) {
	kept, _ := file.Extra[extraDate].(string)
	original, err := time.Parse(time.RFC3339, kept)
	known := err == nil
	date := original
	if edited := file.ModifiedAt; !edited.IsZero() {
		// The clock of GrowthBook, or of the machine that did the import, can be ahead of ours.
		if imported := file.Source.ImportedAt; known && !imported.IsZero() && edited.After(imported) {
			date = date.Add(edited.Sub(imported))
		}
		if edited.After(date) {
			date = edited
		}
	} else if !known {
		others, _ := file.Extra[extraOthers].(map[string]any)
		if other, ok := others[extraDate]; ok {
			return json.Marshal(other) // null, or something else than a date
		}
		if kept != "" {
			return json.Marshal(kept)
		}
		date = time.Now()
	}
	date = date.UTC().Truncate(time.Millisecond)
	last, isDate := decode(vendors.FieldText(before, extraDate)).(string)
	if served, err := time.Parse(time.RFC3339, last); isDate && err == nil && !date.After(served) {
		if sameSections(before, after) {
			return json.Marshal(last)
		}
		date = served.UTC().Truncate(time.Millisecond).Add(time.Millisecond)
	}
	if known && date.Equal(original) {
		return json.Marshal(kept) // written in another way, maybe
	}
	return json.Marshal(date.Format(dateFormat))
}

func sameSections(before, after []vendors.Field) bool {
	for _, s := range after {
		if !bytes.Equal(vendors.FieldText(before, s.Name), s.Text) {
			return false
		}
	}
	return len(before) == len(after)+1 // the date
}

// encryptedDocument encrypts every section that GrowthBook can encrypt, whatever the file says: a flag file written by
// hand, or imported from a document in clear, has no encrypted section. The plain sections stay, empty, like in
// GrowthBook. Only the ones that were not in its document are removed: decryptPayload left null in the encrypted one.
func encryptedDocument(payload []byte, key string) ([]byte, error) {
	list, err := vendors.Fields(payload)
	if err != nil {
		return nil, err
	}
	hidden := map[string]json.RawMessage{}
	for name, plain := range encryptedSections {
		if text := vendors.FieldText(list, plain); text != nil && string(text) != jsonNull {
			if hidden[name], err = encrypt(text, key); err != nil {
				return nil, err
			}
		}
	}
	out := make([]vendors.Field, 0, len(list)+len(hidden))
	for _, e := range list {
		plain, isHidden := encryptedSections[e.Name]
		name := encryptedName(e.Name)
		switch {
		case isHidden && hidden[e.Name] != nil:
			e.Text = hidden[e.Name]
		case isHidden && !isEmptySection(e.Text): // Resolve refuses it
			return nil, fmt.Errorf("%q has a content, but %q has none", e.Name, plain)
		case hidden[name] == nil:
		case string(vendors.FieldText(list, name)) == jsonNull:
			continue
		default:
			e.Text = json.RawMessage(`{}`)
			if e.Name == extraExperiments {
				e.Text = json.RawMessage(`[]`)
			}
		}
		out = append(out, e)
	}
	for _, name := range slices.Sorted(maps.Keys(hidden)) {
		if !vendors.HasField(out, name) {
			out = append(out, vendors.Field{Name: name, Text: hidden[name]})
		}
	}
	return vendors.WriteFields(out)
}

// encryptedName gives the name of a section when it is encrypted, empty when it never is.
func encryptedName(plain string) string {
	for name, of := range encryptedSections {
		if of == plain {
			return name
		}
	}
	return ""
}

func isEmptySection(text json.RawMessage) bool {
	return slices.Contains([]string{`""`, jsonNull}, string(text))
}

// checkNames refuses a section written in another way: the Go SDK reads "SavedGroups" like "savedGroups", the others
// ignore it, and it would not be encrypted.
func checkNames(names iter.Seq[string]) error {
	for name := range names {
		for hidden, plain := range encryptedSections {
			for _, known := range []string{hidden, plain} {
				if name != known && strings.EqualFold(name, known) {
					return fmt.Errorf("the field %q must be written %q", name, known)
				}
			}
		}
	}
	return nil
}

// newCipher never puts the key in its errors.
func newCipher(key string) (cipher.Block, error) {
	secret, err := base64.StdEncoding.DecodeString(key)
	if err != nil {
		return nil, errors.New("the decryption key is not in base 64")
	}
	block, err := aes.NewCipher(secret)
	if err != nil {
		return nil, fmt.Errorf("the decryption key has not a valid length: %d bytes, expected 16, 24 or 32", len(secret))
	}
	return block, nil
}

// encrypt writes "iv.data" like GrowthBook, as a JSON text.
func encrypt(plain []byte, key string) (json.RawMessage, error) {
	block, err := newCipher(key)
	if err != nil {
		return nil, err
	}
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	n := aes.BlockSize - len(plain)%aes.BlockSize
	data := slices.Concat(plain, bytes.Repeat([]byte{byte(n)}, n))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(data, data)
	return json.Marshal(base64.StdEncoding.EncodeToString(iv) + "." + base64.StdEncoding.EncodeToString(data))
}
