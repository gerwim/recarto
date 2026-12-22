package sample; //# def namespace sample

public class Service { //# def class sample.Service
    public static int total(Reader<Integer> counter) { //# def method sample.Service.total; ref Reader
        return counter.read(); //# ref read; call sample.Service.total -> sample.Counter.read
    }

    public static void main(String[] args) { //# def method sample.Service.main
        var item = new Counter(3); //# ref Counter; call sample.Service.main -> sample.Counter.Counter
        System.out.println(total(item)); //# ref total; call sample.Service.main -> sample.Service.total
    }
}
