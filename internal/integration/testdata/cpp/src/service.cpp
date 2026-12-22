#include "counter.hpp"

namespace sample { //# def namespace sample
int total(const Counter<int>& counter) { //# def function sample.total; ref Counter
    return counter.read(); //# ref read; call sample.total -> sample.Counter.read
}
}

int main() { //# def function main
    sample::Count counter; //# ref sample; ref Count
    return sample::total(counter) == 3 ? 0 : 1; //# ref sample; ref total; call main -> sample.total
}
