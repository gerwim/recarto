#pragma once

template <typename T>
T lower_bound_value(T value) { //# def function lower_bound_value
    return value < 0 ? 0 : value;
}
