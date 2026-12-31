package storage

type Tuple[A, B any] struct {
	A A
	B B
}

func (t Tuple[A, B]) Splat() (A, B) {
	return t.A, t.B
}
