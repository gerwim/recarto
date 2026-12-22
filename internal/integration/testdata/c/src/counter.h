#ifndef COUNTER_H
#define COUNTER_H

typedef struct Counter { int value; } Counter; //# def struct Counter
typedef int (*Transform)(int); //# def type Transform

enum State { //# def enum State
    Idle, //# def enum_member State.Idle
    Busy //# def enum_member State.Busy
};

int total(const Counter *counter); //# def declaration total; ref Counter
#endif
