(function_declaration name: [
  (identifier) @name
  (dot_index_expression table: (_) @recv.type field: (identifier) @name)
]) @definition.function
(function_declaration name:
  (method_index_expression table: (_) @recv.type method: (identifier) @name)) @definition.method

; Positional assignment: a function value must correspond to the same slot
; on the left. Restrict this pattern to the first slot on both sides.
(assignment_statement
  (variable_list . name: [
    (identifier) @name
    (dot_index_expression table: (_) @recv.type field: (identifier) @name)])
  (expression_list . value: (function_definition))) @definition.function
(table_constructor (field name: (identifier) @name value: (function_definition)) @definition.function)

(function_call name: [
  (identifier) @name
  (dot_index_expression table: (_) @recv field: (identifier) @name)
  (method_index_expression table: (_) @recv method: (identifier) @name)
]) @reference.call
