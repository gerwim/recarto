package app //# def namespace app

import sample.Counter //# ref sample; ref Counter
import sample.Counter.Companion.from //# ref sample; ref Counter; ref Companion; ref from

object Registry { //# def class app.Registry
    const val DEFAULT = 5 //# def property app.Registry.DEFAULT
    val active = Counter(DEFAULT) //# def property app.Registry.active; ref Counter; ref DEFAULT

    fun current() = active.read() //# def method app.Registry.current; ref active; ref read; call app.Registry.current -> sample.Counter.read

    fun initial(): Counter = Counter.from(DEFAULT) //# def method app.Registry.initial; ref Counter; ref from; ref DEFAULT; call app.Registry.initial -> sample.Counter.from
}
