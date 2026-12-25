#include "counter.h"

#define SCALE(x) ((x) * 2) //# def macro SCALE

static int twice(int value) { //# def function twice
    return SCALE(value); //# ref SCALE
}

int total(const Counter *counter) { //# def function total; ref Counter
    return twice(counter->value); //# ref twice; call total -> twice
}
