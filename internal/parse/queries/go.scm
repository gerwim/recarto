(function_declaration name: (identifier) @name) @definition.function
(method_declaration receiver: (parameter_list (parameter_declaration type: (_) @recv.type)) name: (field_identifier) @name) @definition.method
(method_elem name: (field_identifier) @name) @definition.method
[(type_spec name: (type_identifier) @name)
 (type_alias name: (type_identifier) @name)] @definition.type

(call_expression function: (identifier) @name) @reference.call
(call_expression function: (selector_expression operand: (_) @recv field: (field_identifier) @name)) @reference.call
; parenthesized callees — (f)(x), (obj.m)()
(call_expression function: (parenthesized_expression (identifier) @name)) @reference.call
(call_expression function: (parenthesized_expression (selector_expression operand: (_) @recv field: (field_identifier) @name))) @reference.call
; The Go grammar parses F[T](x) as a conversion and F[T]() / F[T](x,y)
; as calls on an index expression. Restrict the latter to type-like indices.
(type_conversion_expression type: (generic_type type: [
  (type_identifier) @name
  (qualified_type package: (package_identifier) @recv name: (type_identifier) @name)
])) @reference.call
(call_expression function: (index_expression operand: [
  (identifier) @name
  (selector_expression operand: (_) @recv field: (field_identifier) @name)
] index: [(identifier) (selector_expression) (unary_expression operator: "*")])) @reference.call
(import_spec path: [(interpreted_string_literal) (raw_string_literal)] @name) @reference.import

; Parameter types include method receivers. Pair initializer lists by
; position in Go, since a query matching both lists would form a product.
(parameter_declaration name: (identifier) @bind.name type: (_) @bind.type)
(var_spec name: (identifier) @bind.local type: (_) @bind.type)
(short_var_declaration) @go.values
(var_spec !type value: (expression_list)) @go.values
