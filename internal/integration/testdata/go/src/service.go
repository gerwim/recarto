package counter

func Total() int { //# def function Total
	a, b := Box[int]{Value: 1}, &Box[int]{Value: 2} //# ref Box
	return a.Read() + Unwrap[int](b)                //# ref Read; ref Unwrap; call Total -> Box.Read; call Total -> Unwrap
}

type Display struct{ Label } //# def type Display; ref Label

func (d Display) Current() (string, int) { //# def method Display.Current; ref Display
	r, err := Load() //# ref Load; call Display.Current -> Load
	if err != nil {
		return "", 0
	}
	return d.Text(), r.Read() //# ref Text; ref Read; call Display.Current -> Label.Text; call Display.Current -> Reader.Read
}
