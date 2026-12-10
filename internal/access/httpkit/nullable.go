package httpkit

import "github.com/oapi-codegen/nullable"

func Nullable[T any](value *T) nullable.Nullable[T] {
	if value == nil {
		return nullable.NewNullNullable[T]()
	}
	return nullable.NewNullableWithValue(*value)
}

func Pointer[T any](value nullable.Nullable[T]) *T {
	present, err := value.Get()
	if err != nil {
		return nil
	}
	return &present
}
