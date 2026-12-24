#include "counter.hpp"
#include "gate.hpp"
#include "limit.h"

namespace sample { //# def namespace sample
int total(const Counter<int>& counter) { //# def function sample.total; ref Counter
    return counter.read(); //# ref read; call sample.total -> sample.Counter.read
}
}

int main() { //# def function main
    sample::Count counter; //# ref sample; ref Count
    int count = sample::total(counter); //# ref sample; ref total; call main -> sample.total
    return lower_bound_value(count) == 3 ? 0 : 1; //# ref lower_bound_value; call main -> lower_bound_value
}
