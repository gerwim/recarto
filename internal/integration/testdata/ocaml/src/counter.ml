module Counter = struct (*# def module Counter *)
  type reading = { (*# def type Counter.reading *)
    value : int; (*# def field Counter.reading.value *)
  }

  type state = (*# def type Counter.state *)
    | Empty (*# def enum_variant Counter.state.Empty *)
    | Sample of reading (*# def enum_variant Counter.state.Sample; ref reading; link Sample -> reading *)

  let double n = n * 2 (*# def function Counter.double *)
  let read = function (*# def function Counter.read *)
    | Empty -> 0 (*# ref Empty *)
    | Sample item -> double item.value (*# ref value; ref Sample; ref double; call read -> double; link read -> value *)
end

let result = Counter.Sample { Counter.value = 3 } (*# def binding result; ref Counter; ref value; ref Sample *)
let run () = result |> Counter.read (*# def function run; ref Counter; ref read; ref result; call run -> Counter.read *)
