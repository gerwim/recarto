#pragma once
#define PUBLIC_TEMPLATE

namespace policy { //# def namespace policy
inline bool ready() { return true; } //# def function policy.ready
}

template <typename T>
struct Trait { //# def struct Trait
    static constexpr bool active = true;
};

PUBLIC_TEMPLATE
template <typename T> class Batch { //# def class Batch
    void allowed() { //# def method Batch.allowed
        if (Trait<T>::active && !policy::ready()) { return; } //# ref Trait; ref policy; ref ready; call Batch.allowed -> policy.ready
    }
};

template <typename T> struct Filter; //# ref Filter
template <typename T>
struct Filter<T*> { //# def struct Filter
    bool accepts() const { return policy::ready(); } //# def method Filter.accepts; ref policy; ref ready; call Filter.accepts -> policy.ready
};
