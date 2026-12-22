package sample //# def namespace sample

trait Reader[T] { //# def trait sample.Reader
  def read(): T //# def method sample.Reader.read
}

trait Tagged //# def trait sample.Tagged

final class Counter(value: Int) extends Reader[Int] with Tagged { //# def class sample.Counter; ref Reader; ref Tagged; impl Counter of Reader; impl Counter of Tagged
  override def read(): Int = value //# def method sample.Counter.read
}

object Service { //# def class sample.Service
  def total(counter: Reader[Int]): Int = { //# def method sample.Service.total; ref Reader
    counter.read() //# ref read; call sample.Service.total -> sample.Counter.read
  }

  def main(args: Array[String]): Unit = { //# def method sample.Service.main
    val item = new Counter(3) //# ref Counter
    println(total(item)) //# ref total; call sample.Service.main -> sample.Service.total
  }
}
