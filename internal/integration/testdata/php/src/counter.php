<?php
namespace Sample; //# def namespace Sample

interface Reader { //# def interface Sample.Reader
    public function read(): int; //# def method Sample.Reader.read
}

trait Scaling { //# def trait Sample.Scaling
    private function twice(int $n): int { //# def method Sample.Scaling.twice
        return $n * 2;
    }
}

class Counter implements Reader { //# def class Sample.Counter; ref Reader; impl Counter of Reader
    use Scaling; //# ref Scaling; impl Counter of Scaling

    public int $value = 3; //# def property Sample.Counter.value

    public function read(): int { //# def method Sample.Counter.read
        return $this->twice($this->value); //# ref twice; ref value; call Sample.Counter.read -> Sample.Scaling.twice
    }
}

function total(?Reader $counter): int { //# def function Sample.total; ref Reader
    return $counter?->read() ?? 0; //# ref read; call Sample.total -> Sample.Counter.read
}

echo total(new Counter()); //# ref Counter; ref total
