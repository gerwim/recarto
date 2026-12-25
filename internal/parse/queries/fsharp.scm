(namespace name: (long_identifier) @name) @definition.namespace
(named_module name: (long_identifier) @name) @definition.module
(module_defn (identifier) @name) @definition.module
(import_decl (long_identifier) @name) @reference.import

(exception_definition exception_name: (long_identifier) @name) @definition.exception
(type_definition [
  (anon_type_defn (type_name type_name: (identifier) @name))
  (delegate_type_defn (type_name type_name: (identifier) @name))
  (enum_type_defn (type_name type_name: (identifier) @name))
  (interface_type_defn (type_name type_name: (identifier) @name))
  (record_type_defn (type_name type_name: (identifier) @name))
  (type_abbrev_defn (type_name type_name: (identifier) @name))
  (type_declaration (type_name type_name: (identifier) @name))
  (type_extension (type_name type_name: (identifier) @name))
  (union_type_defn (type_name type_name: (identifier) @name))
]) @definition.type
(record_field (identifier) @name) @definition.property
(enum_type_case (identifier) @name) @definition.enum_member
(union_type_case (identifier) @name) @definition.constructor
(interface_implementation (simple_type (long_identifier (identifier) @name .))) @reference.implements
(member_defn (member_signature . (identifier) @name)) @definition.method
; Both instance.method and static member Method.
(member_defn (method_or_prop_defn name: (property_or_ident (identifier) @name .)
  args: (_))) @definition.method
(member_defn (method_or_prop_defn name: (property_or_ident (identifier) @name .)
  !args)) @definition.property

(function_or_value_defn (function_declaration_left (identifier) @name)) @definition.function
; Exclude values introduced inside function bodies.
[
  (file (declaration_expression (function_or_value_defn
    (value_declaration_left (identifier_pattern (long_identifier_or_op (identifier) @name)))) @definition.binding))
  (namespace (declaration_expression (function_or_value_defn
    (value_declaration_left (identifier_pattern (long_identifier_or_op (identifier) @name)))) @definition.binding))
  (named_module (declaration_expression (function_or_value_defn
    (value_declaration_left (identifier_pattern (long_identifier_or_op (identifier) @name)))) @definition.binding))
  (module_defn (declaration_expression (function_or_value_defn
    (value_declaration_left (identifier_pattern (long_identifier_or_op (identifier) @name)))) @definition.binding))
]
(application_expression . (long_identifier_or_op) @name) @reference.call
(infix_expression (infix_op) @_pipe . (long_identifier_or_op) @name
  (#eq? @_pipe "|>")) @reference.call
(typed_pattern (identifier_pattern (long_identifier_or_op (identifier) @bind.name))
  (simple_type (long_identifier (identifier) @bind.type .)))
(function_or_value_defn
  (value_declaration_left (identifier_pattern (long_identifier_or_op (identifier) @bind.name)))
  body: (application_expression . (long_identifier_or_op (identifier) @bind.type))
  (#match? @bind.type "^[A-Z]"))
