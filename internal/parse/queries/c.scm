; Shared by C and C++. Pointer returns and parenthesized declarators
; need the same unwrapping as function-pointer typedefs (see cfamily.go).
(function_definition declarator: (_) @name) @definition.function
(declaration declarator: (function_declarator declarator: (identifier) @name)) @definition.declaration
(type_definition declarator: (_) @name) @definition.type
(struct_specifier name: (type_identifier) @name body: (_)) @definition.struct
(union_specifier name: (type_identifier) @name body: (_)) @definition.union
(enum_specifier name: (type_identifier) @name body: (_)) @definition.enum
(enumerator name: (identifier) @name) @definition.enum_member
(preproc_function_def name: (identifier) @name) @definition.macro

(preproc_include path: [(string_literal) (system_lib_string)] @name) @reference.import
(call_expression function: [
  (identifier) @name
  (field_expression argument: (_) @recv field: (field_identifier) @name)
]) @reference.call
