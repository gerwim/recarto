(variable_declaration . (identifier) @name (struct_declaration)) @definition.struct
(variable_declaration . (identifier) @name (union_declaration)) @definition.union
(variable_declaration . (identifier) @name (enum_declaration)) @definition.enum
(variable_declaration . (identifier) @name (error_set_declaration)) @definition.type
(enum_declaration (container_field name: (identifier) @name) @definition.enum_member)
(function_declaration name: (identifier) @name) @definition.function
(test_declaration (string (string_content) @name)) @definition.test

(builtin_function (builtin_identifier) @_import
  (arguments (string (string_content) @name))
  (#eq? @_import "@import")) @reference.import
(call_expression function: [
  (identifier) @name
  (field_expression object: (_) @recv member: (identifier) @name)
]) @reference.call
(parameter name: (identifier) @bind.name type: (_) @bind.type)
(variable_declaration . (identifier) @bind.name type: (_) @bind.type)
(variable_declaration !type . (identifier) @bind.name
  (struct_initializer . [(identifier) (field_expression)] @bind.type))
