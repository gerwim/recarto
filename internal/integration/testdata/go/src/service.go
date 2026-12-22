package counter

func Total() int { //# def function Total
	a, b := Box[int]{Value: 1}, &Box[int]{Value: 2} //# ref Box
	return a.Read() + Unwrap[int](b)                //# ref Read; ref Unwrap; call Total -> Box.Read; call Total -> Unwrap
}
