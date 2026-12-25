defprotocol Reader do ## def trait Reader
  def read(value) ## def method Reader.read
end

defimpl Reader, for: Integer do ## def impl Integer; ref Reader; impl Integer of Reader
  def read(value), do: value ## def method Integer.read
end

defmodule Sample.Counter do ## def module Sample.Counter
  def total(value) when is_integer(value) do ## def function Sample.Counter.total
    value |> Reader.read() |> twice() ## ref Reader; ref read; ref twice; call Sample.Counter.total -> Reader.read; call Sample.Counter.total -> Sample.Counter.twice
  end

  defp twice(value), do: value * 2 ## def function Sample.Counter.twice
end

IO.puts(Sample.Counter.total(3)) ## ref Counter; ref total
