package promotion

import (
	"reflect"
)

func ConvertContract[To, From any](from From) (To, error) {
	return Convert[To](nullablesAsNull(reflect.ValueOf(from)).Interface())
}

func nullablesAsNull(value reflect.Value) reflect.Value {
	if !value.IsValid() {
		return value
	}
	if isNullable(value.Type()) {
		return nullableAsNull(value)
	}
	switch value.Kind() {
	case reflect.Pointer:
		if value.IsNil() {
			return reflect.Zero(value.Type())
		}
		converted := reflect.New(value.Type().Elem())
		converted.Elem().Set(nullablesAsNull(value.Elem()))
		return converted
	case reflect.Struct:
		converted := reflect.New(value.Type()).Elem()
		converted.Set(value)
		for i := range value.NumField() {
			if value.Type().Field(i).PkgPath != "" {
				continue
			}
			converted.Field(i).Set(nullablesAsNull(value.Field(i)))
		}
		return converted
	case reflect.Slice:
		if value.IsNil() {
			return reflect.Zero(value.Type())
		}
		converted := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
		for i := range value.Len() {
			converted.Index(i).Set(nullablesAsNull(value.Index(i)))
		}
		return converted
	default:
		return value
	}
}

func nullableAsNull(value reflect.Value) reflect.Value {
	converted := reflect.MakeMapWithSize(value.Type(), 1)
	empty := reflect.Zero(value.Type().Elem())
	isSet := reflect.ValueOf(true)
	if value.Len() == 0 {
		converted.SetMapIndex(reflect.ValueOf(false), empty)
		return converted
	}
	if specified := value.MapIndex(isSet); specified.IsValid() {
		converted.SetMapIndex(isSet, nullablesAsNull(specified))
		return converted
	}
	converted.SetMapIndex(reflect.ValueOf(false), empty)
	return converted
}

func isNullable(kind reflect.Type) bool {
	return kind.Kind() == reflect.Map && kind.Key().Kind() == reflect.Bool && kind.PkgPath() == "github.com/oapi-codegen/nullable"
}
