(module_definition (module_binding (module_name) @name) @definition.module)
(module_type_definition (module_type_name) @name) @definition.interface
(open_module (module_path) @name) @reference.import
[(module_path (module_name) @name)
 (extended_module_path (module_name) @name)] @reference.module
(module_type_path (module_type_name) @name) @reference.type

(class_definition (class_binding (class_name) @name) @definition.class)
(class_type_definition (class_type_binding (class_type_name) @name) @definition.class)
[(class_path (class_name) @name)
 (class_type_path (class_type_name) @name)] @reference.type
(method_definition (method_name) @name) @definition.method
(method_invocation (method_name) @name) @reference.call

(type_definition
  (type_binding name: [
    (type_constructor) @name
    (type_constructor_path (type_constructor) @name)
  ]) @definition.type)
(type_constructor_path (type_constructor) @name) @reference.type
[(constructor_declaration (constructor_name) @name)
 (tag_specification (tag) @name)] @definition.enum_variant
[(constructor_path (constructor_name) @name)
 (tag) @name] @reference.variant
(field_declaration (field_name) @name) @definition.field
(field_path (field_name) @name) @reference.field

; A let binding is a function when it takes parameters or binds a lambda.
(value_definition (let_binding pattern: [
  (value_name) @name (parenthesized_operator (_) @name)
]) @definition.binding)
(external (value_name) @name) @definition.function
(application_expression function: (value_path
  (module_path)? @recv
  [(value_name) @name (parenthesized_operator (_) @name)])) @reference.call
(infix_expression
  left: (value_path (module_path)? @recv [(value_name) @name (parenthesized_operator (_) @name)])
  operator: (concat_operator) @_op (#eq? @_op "@@")) @reference.call
(infix_expression
  operator: (rel_operator) @_op (#eq? @_op "|>")
  right: (value_path (module_path)? @recv [(value_name) @name (parenthesized_operator (_) @name)])) @reference.call

; User-defined operators, including let* and and*.
[(prefix_expression operator: (prefix_operator) @name)
 (hash_expression operator: (hash_operator) @name)
 (infix_expression operator: (_) @name)
 (indexing_operator_path (indexing_operator) @name)
 (value_definition [(let_operator) (let_and_operator)] @name)
 (match_expression (match_operator) @name)] @reference.operator
