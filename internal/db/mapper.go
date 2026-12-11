package db

func ToInt16Ptr[T ~int](v *T) *int16 {
	if v == nil {
		return nil
	}
	n := int16(*v)
	return &n
}

func FromInt16Ptr[T ~int](v *int16) *T {
	if v == nil {
		return nil
	}
	e := T(*v)
	return &e
}
