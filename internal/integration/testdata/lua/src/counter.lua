local Counter = {}

local function twice(value) --# def function twice
  return value * 2
end

function Counter:read() --# def method Counter.read
  return self.value
end

function Counter:total() --# def method Counter.total
  return twice(self:read()) --# ref twice; ref read; call Counter.total -> Counter.read; call Counter.total -> twice
end

Counter.start = function() --# def function Counter.start
  Counter.value = 3
  return Counter:total() --# ref total; call Counter.start -> Counter.total
end

return Counter
