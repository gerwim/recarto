#pragma once

namespace sample { //# def namespace sample
class Reader { //# def class sample.Reader
public:
    virtual int read() const = 0; //# def method sample.Reader.read
};

template <typename T>
struct Counter : Reader { //# def struct sample.Counter; ref Reader; impl Counter of Reader
    int read() const override { //# def method sample.Counter.read
        return 3;
    }
};

using Count = Counter<int>; //# def type sample.Count; ref Counter
}
