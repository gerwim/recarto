(namespace_definition name: (_) @name) @definition.namespace
(class_specifier name: (type_identifier) @name body: (_)) @definition.class
; Retain the enclosing type for partial and explicit specializations.
; As for out-of-line methods, use the base name without template arguments.
(class_specifier name: (template_type name: (type_identifier) @name) body: (_)) @definition.class
(struct_specifier name: (template_type name: (type_identifier) @name) body: (_)) @definition.struct
(union_specifier name: (template_type name: (type_identifier) @name) body: (_)) @definition.union
(alias_declaration name: (type_identifier) @name) @definition.type
(field_declaration declarator: (function_declarator declarator: (field_identifier) @name)) @definition.declaration
(base_class_clause [(type_identifier) (qualified_identifier) (template_type)] @type.name @reference.extends)
(call_expression function: [
  (qualified_identifier) @name
  (template_function name: (identifier) @name)
  (field_expression argument: (_) @recv field: (template_method name: (field_identifier) @name))
]) @reference.call
(new_expression type: (_) @type.name) @reference.creation

(parameter_declaration type: (_) @bind.type declarator: (_) @bind.name)
(declaration type: (_) @bind.type declarator: (_) @bind.name)
(field_declaration type: (_) @bind.type declarator: (_) @bind.name)
