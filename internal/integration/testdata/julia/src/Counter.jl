module Counter ## def module Counter

abstract type Reader end ## def type Counter.Reader

struct Box{T} <: Reader ## def struct Counter.Box; ref Reader; impl Box of Reader
    value::T
end

twice(value) = value * 2 ## def function Counter.twice

function total(item::Box{T}) where T ## def function Counter.total; ref Box
    return twice(item.value) ## ref twice; call total -> twice
end

end
