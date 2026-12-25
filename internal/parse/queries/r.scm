(binary_operator lhs: [(identifier) (string)] @name
  operator: ["<-" "<<-" "="] rhs: (function_definition)) @definition.function

(call function: [
  (identifier) @name
  (namespace_operator lhs: (identifier) @recv rhs: (identifier) @name)
  (extract_operator lhs: (_) @recv rhs: (identifier) @name)
]) @reference.call
