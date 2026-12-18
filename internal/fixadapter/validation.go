package fixadapter

import (
	"bytes"

	"github.com/quickfixgo/quickfix"
	"github.com/quickfixgo/quickfix/datadictionary"
)

func validationSettings() quickfix.ValidatorSettings {
	return quickfix.ValidatorSettings{
		CheckFieldsOutOfOrder: true,
		CheckFieldsHaveValues: true,
		RejectInvalidMessage:  true,
	}
}

// proxyValidator leaves scalar business values to the peer. QuickFIX must
// still walk the original fields: FieldMap alone hides duplicate tags.
type proxyValidator struct {
	dict *datadictionary.DataDictionary
}

func (v proxyValidator) Validate(m *quickfix.Message) quickfix.MessageRejectError {
	typ, err := m.MsgType()
	if err != nil {
		return err
	}
	def := v.dict.Messages[typ]
	if def == nil {
		return quickfix.InvalidMessageType()
	}

	// Ask QuickFIX which tags are actually at body level. Only those tags
	// can become scalar extensions. A misplaced leg field must not silently
	// become an order field, or overwrite a previous value in the same leg.
	parsed := quickfix.NewMessage()
	if err := quickfix.ParseMessageWithDataDictionary(parsed, bytes.NewBuffer(m.Bytes()), v.dict, v.dict); err != nil {
		return quickfix.NewMessageRejectError("gateway: invalid application structure", 5, nil)
	}
	tags := parsed.Body.Tags()
	body := &datadictionary.MessageDef{
		Fields:       make(map[int]*datadictionary.FieldDef, len(tags)),
		RequiredTags: make(datadictionary.TagSet),
	}
	types := make(map[int]*datadictionary.FieldType, len(tags))
	for tag := range def.RequiredTags {
		if def.Fields[tag].IsGroup() {
			body.RequiredTags.Add(tag)
		}
	}
	for _, tag := range tags {
		k := int(tag)
		f := def.Fields[k]
		if f != nil && f.IsGroup() {
			body.Fields[k] = f
			types[k] = f.FieldType
			groupTypes(types, f.Fields)
		}
	}
	for _, tag := range tags {
		k := int(tag)
		if body.Fields[k] != nil {
			continue
		}
		if tag <= 0 {
			return quickfix.InvalidTagNumber(tag)
		}
		if types[k] != nil && def.Fields[k] == nil {
			return quickfix.TagNotDefinedForThisMessageType(tag)
		}
		if f := v.dict.FieldTypeByTag[k]; f != nil && f.Type == "NUMINGROUP" {
			return quickfix.TagNotDefinedForThisMessageType(tag)
		}
		types[k] = datadictionary.NewFieldType("", k, "STRING")
		body.Fields[k] = datadictionary.NewFieldDef(types[k], false)
	}

	// Use separate views of the same FIX 4.4 dictionary. The original
	// header/trailer rules remain intact. Check even user-defined tags
	// against the actual body layout so a duplicate cannot escape the walk.
	app := &datadictionary.DataDictionary{
		Messages:       map[string]*datadictionary.MessageDef{typ: body},
		FieldTypeByTag: types,
	}
	settings := validationSettings()
	settings.CheckUserDefinedFields = true
	return quickfix.NewValidator(settings, app, v.dict).Validate(parsed)
}

func groupTypes(types map[int]*datadictionary.FieldType, fields []*datadictionary.FieldDef) {
	for _, f := range fields {
		if f.IsGroup() {
			types[f.Tag()] = f.FieldType
			groupTypes(types, f.Fields)
		} else {
			types[f.Tag()] = datadictionary.NewFieldType("", f.Tag(), "STRING")
		}
	}
}
