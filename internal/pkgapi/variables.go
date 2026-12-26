package pkgapi

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/99designs/gqlgen/graphql/errcode"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/validator"
	"github.com/vektah/gqlparser/v2/validator/core"
)

// checkVariables checks the JSON value of each declared variable against
// the built-in scalar of its type, in lists also each element (Spec 7.7
// "Request errors": a variable that does not coerce gets 400). The rules
// are those of GraphQL input coercion: Int takes an integer number from
// -2^31 to 2^31-1 only (a signed 32-bit integer), Float a number only,
// String a string only and Boolean a boolean only. gqlparser
// (validator.VariableValues) checks the reflect kind of the value, and a
// json.Number has the kind of a string, so it alone would take "5" for Int
// and 12 for String; it also converts an Int with 64 bits and checks no
// range. ID takes a string or an integer, and gqlparser checks it. A null
// value, an absent variable and the other types are left to gqlparser. The
// variables come from decodeRequest (UseNumber), so a number is a
// json.Number.
func checkVariables(op *ast.OperationDefinition, vars map[string]any) *gqlerror.Error {
	for _, d := range op.VariableDefinitions {
		v, ok := vars[d.Variable]
		if !ok {
			continue
		}
		if msg := coerces(d.Type, v); msg != "" {
			e := codedError(errcode.ValidationFailed, fmt.Sprintf("variable $%s: %s", d.Variable, msg))
			e.Path = ast.Path{ast.PathName("variable"), ast.PathName(d.Variable)}
			return e
		}
	}
	return nil
}

// coerces returns "" if the value v coerces to the type t, else the reason.
func coerces(t *ast.Type, v any) string {
	if v == nil {
		return ""
	}
	if t.Elem != nil {
		list, ok := v.([]any)
		if !ok { // a single value coerces to a list of one (GraphQL input coercion)
			return coerces(t.Elem, v)
		}
		for _, e := range list {
			if msg := coerces(t.Elem, e); msg != "" {
				return msg
			}
		}
		return ""
	}
	var ok bool
	switch t.NamedType {
	case "Int":
		n, isNum := v.(json.Number)
		ok = isNum && isInteger(n)
	case "Float":
		_, ok = v.(json.Number)
	case "String":
		_, ok = v.(string)
	case "Boolean":
		_, ok = v.(bool)
	default:
		return ""
	}
	if ok {
		return ""
	}
	return fmt.Sprintf("a %s value does not coerce to %s", jsonKind(v), t.NamedType)
}

// isInteger reports whether a JSON number is written as an integer in the
// range of Int, a signed 32-bit integer.
func isInteger(n json.Number) bool {
	_, err := strconv.ParseInt(string(n), 10, 32)
	return err == nil
}

// intRangeRule is a rule of the validation of the document: an Int literal
// outside the range of a signed 32-bit integer is an error, also in the
// default value of a variable and in a list (Spec 7.7 "Request errors": a
// failed rule of the validation of the document). The rule
// ValuesOfCorrectType of gqlparser reads an Int literal with 64 bits and
// checks no range; it reports a literal outside 64 bits itself.
var intRangeRule = validator.Rule{Name: "IntRange", RuleFunc: func(o *validator.Events, add validator.AddErrFunc) {
	o.OnValue(func(_ *validator.Walker, v *ast.Value) {
		if v.Kind != ast.IntValue || v.Definition == nil || v.Definition.Kind != ast.Scalar || v.Definition.Name != "Int" {
			return
		}
		if _, err := strconv.ParseInt(v.Raw, 10, 64); err != nil {
			return // ValuesOfCorrectType
		}
		if _, err := strconv.ParseInt(v.Raw, 10, 32); err != nil {
			add(validator.Message("Int cannot represent non 32-bit signed integer value: %s", v.Raw), core.At(v.Position))
		}
	})
}}

// jsonKind names the JSON type of a decoded value for the error message
// (the message holds no value of the request).
func jsonKind(v any) string {
	switch v.(type) {
	case json.Number:
		return "number"
	case string:
		return "string"
	case bool:
		return "boolean"
	case []any:
		return "list"
	case map[string]any:
		return "object"
	default:
		return "JSON"
	}
}
