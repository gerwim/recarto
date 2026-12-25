package counter

type Reader[T any] interface { //# def type Reader
	Read() T //# def method Reader.Read
}

type Box[T any] struct{ Value T } //# def type Box

type Count = Box[int] //# def type Count; ref Box

func (b *Box[T]) Read() T { //# def method Box.Read; ref Box
	return b.Value
}

func Unwrap[T any](r Reader[T]) T { //# def function Unwrap; ref Reader
	return r.Read() //# ref Read; call Unwrap -> Reader.Read
}

func Load() (Reader[int], error) { //# def function Load; ref Reader
	return &Box[int]{Value: 3}, nil //# ref Box
}

type Label struct{} //# def type Label

func (Label) Text() string { //# def method Label.Text; ref Label
	return "total"
}
