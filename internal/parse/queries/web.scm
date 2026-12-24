; Shared by JavaScript, TypeScript and TSX.
(function_declaration name: (identifier) @name) @definition.function
(generator_function_declaration name: (identifier) @name) @definition.function
(method_definition name: [(property_identifier) (private_property_identifier)] @name) @definition.method
(class_declaration name: (_) @name) @definition.class
(class name: (_) @name) @definition.class

(variable_declarator name: (identifier) @name value: [(arrow_function) (function_expression) (generator_function)]) @definition.function
; A factory can bind a wrapped callback without proving the type of the
; return value. webCallback restricts these to generator and curried forms.
(variable_declarator name: (identifier) @name
  value: (call_expression arguments: (arguments .
    [(arrow_function) (function_expression) (generator_function)] .))) @definition.binding

(assignment_expression left: (identifier) @name right: [(arrow_function) (function_expression) (generator_function)]) @definition.function
(assignment_expression left: (member_expression property: (property_identifier) @name) right: [(arrow_function) (function_expression) (generator_function)]) @definition.function
(pair key: (property_identifier) @name value: [(arrow_function) (function_expression) (generator_function)]) @definition.method

(call_expression function: (identifier) @name) @reference.call
(call_expression function: (member_expression object: (_) @recv property: [(property_identifier) (private_property_identifier)] @name)) @reference.call
(new_expression constructor: [(identifier) @name (member_expression property: (property_identifier) @name)]) @reference.creation
(variable_declarator name: (identifier) @bind.local value: (new_expression constructor: [
  (identifier) @bind.type
  (member_expression property: (property_identifier) @bind.type)
]))

(import_statement source: (string) @name) @reference.import
(export_statement source: (string) @name) @reference.import
(call_expression function: (import) arguments: (arguments . (string) @name)) @reference.import
(call_expression function: (identifier) @_loader arguments: (arguments . (string) @name)
  (#eq? @_loader "require")) @reference.import

(decorator [
  (identifier) @name
  (member_expression property: (property_identifier) @name)
  (call_expression function: [(identifier) @name (member_expression property: (property_identifier) @name)])
]) @reference.annotation

; Imported functions can be shadowed without another function declaration.
; Check binding patterns and assignments before attributing a bare call.
(formal_parameters) @web.binding
(arrow_function parameter: (identifier) @web.binding)
(variable_declarator name: (_) @web.binding)
(catch_clause parameter: (_) @web.binding)
(function_expression name: (identifier) @web.binding)
(generator_function name: (identifier) @web.binding)
(for_in_statement left: (_) @web.write)
(assignment_expression left: (_) @web.write)
(augmented_assignment_expression left: (_) @web.write)
(update_expression argument: (_) @web.write)
(with_statement) @web.write
(namespace_import (identifier) @web.binding)
