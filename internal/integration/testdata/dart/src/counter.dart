abstract class Reader<T> { //# def class Reader
  T read(); //# def method Reader.read
}

mixin Scaling { //# def trait Scaling
  int twice(int n) => n * 2; //# def method Scaling.twice
}

class Counter with Scaling implements Reader<int> { //# def class Counter; ref Reader; ref Scaling; impl Counter of Scaling; impl Counter of Reader
  final int value; //# def property Counter.value

  const Counter(this.value); //# def constructor Counter.Counter; ref value

  @override //# annot override on Counter.read
  int read() { //# def method Counter.read
    return twice(value); //# ref twice; ref value; call Counter.read -> Scaling.twice
  }
}

int total(Counter item) => item.read(); //# def function total; ref read; ref Counter; call total -> Counter.read

void main() { //# def function main
  final counter = const Counter(3); //# ref Counter; call main -> Counter.Counter
  print(total(counter)); //# ref total; call main -> total
}
