package sample; //# def namespace sample

interface Reader<T> { //# def interface sample.Reader
    T read(); //# def method sample.Reader.read
}

public final class Counter implements Reader<Integer> { //# def class sample.Counter; ref Reader; impl Counter of Reader
    private final int value;

    public Counter(int initial) { //# def constructor sample.Counter.Counter
        value = initial;
    }

    @Override //# annot Override on sample.Counter.read
    public Integer read() { //# def method sample.Counter.read
        return value;
    }
}
