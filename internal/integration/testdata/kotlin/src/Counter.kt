package sample //# def namespace sample

interface Reader<T> { //# def interface sample.Reader
    fun read(): T //# def method sample.Reader.read
}

class Counter(private val value: Int) : Reader<Int> { //# def class sample.Counter; ref Reader; impl Counter of Reader
    companion object { fun from(value: Int): Counter = Counter(value) } //# def method sample.Counter.from; ref Counter
    override fun read(): Int = value //# def method sample.Counter.read
}

object Service { //# def class sample.Service
    fun total(counter: Reader<Int>): Int { //# def method sample.Service.total; ref Reader
        return counter.read() //# ref read; call sample.Service.total -> sample.Counter.read
    }
}

fun main() { //# def function sample.main
    val item = Counter.from(3) //# ref Counter; ref from; call sample.main -> sample.Counter.from
    println(Service.total(item)) //# ref Service; ref total; call sample.main -> sample.Service.total
}
