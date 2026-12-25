(package_header (qualified_identifier) @name) @definition.namespace
(import (qualified_identifier (identifier) @name .)) @reference.import
(class_declaration "class" name: (identifier) @name) @definition.class
; The grammar can read a marker annotation following an attribute as
; three infix operands. Match only the actual declaration keywords.
((infix_expression . (identifier) @_annotation . (identifier) @_class . (identifier) @name .) @definition.class
 (#eq? @_annotation "annotation") (#eq? @_class "class"))
(class_declaration "interface" name: (identifier) @name) @definition.interface
(enum_entry . (identifier) @name) @definition.enum_member
(object_declaration name: (identifier) @name) @definition.class
(companion_object name: (identifier) @name) @definition.class
(type_alias type: (identifier) @name) @definition.type
(function_declaration name: (identifier) @name) @definition.function

; Only package and object properties can be imported directly.
(source_file (property_declaration (variable_declaration (identifier) @name)) @definition.property)
(object_declaration (class_body (property_declaration (variable_declaration (identifier) @name)) @definition.property))
(companion_object (class_body (property_declaration (variable_declaration (identifier) @name)) @definition.property))
; The same infix recovery occurs for annotated package constants.
((source_file (assignment left: (annotated_expression
   (infix_expression . (identifier) @_const . (identifier) @_val . (identifier) @name .))) @definition.property)
 (#eq? @_const "const") (#eq? @_val "val"))

(delegation_specifier (constructor_invocation (user_type) @type.name)) @reference.extends
(delegation_specifier (user_type) @type.name) @reference.implements
(annotation [(user_type) @type.name (constructor_invocation (user_type) @type.name)]) @reference.annotation
(call_expression . (identifier) @name) @reference.call
(call_expression . (navigation_expression . (_) @recv (identifier) @name .)) @reference.call

(parameter (identifier) @bind.name [(user_type) (nullable_type)] @bind.type)
(class_parameter (identifier) @bind.name [(user_type) (nullable_type)] @bind.type)
(variable_declaration (identifier) @bind.name [(user_type) (nullable_type)] @bind.type)
(property_declaration (variable_declaration (identifier) @bind.name .)
  (call_expression . (identifier) @bind.type)
  (#match? @bind.type "^[A-Z]"))
