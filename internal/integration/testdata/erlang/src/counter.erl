-module(counter). %# def module counter
-export([total/1, add/2]). %# ref add; ref total

-define(TWICE(Value), ((Value) * 2)). %# def macro counter.TWICE
-type count() :: non_neg_integer(). %# def type counter.count

-spec add(count(), count()) -> count(). %# ref count; ref add
add(A, B) -> A + B. %# def function counter.add

-spec total([count()]) -> count(). %# ref count; ref total
total([]) -> 0; %# def function counter.total
% The clauses form a single definition.
total([Head | Tail]) when Head >= 0 -> %# ref total
    Rest = lists:sum(Tail),
    add(?TWICE(Head), Rest). %# ref TWICE; ref add; call total -> add; link total -> TWICE
