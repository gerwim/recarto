(uri (string_literal) @name) @reference.import
(class_definition name: (identifier) @name) @definition.class
(mixin_declaration (mixin) . (identifier) @name) @definition.trait
(extension_declaration name: (identifier) @name) @definition.extension
(enum_declaration name: (identifier) @name) @definition.enum
(enum_constant name: (identifier) @name) @definition.enum_member
(type_alias . (type_identifier) @name) @definition.type
(declaration (initialized_identifier_list (initialized_identifier . (identifier) @name))) @definition.property

; Member signatures are wrapped in method_signature or declaration.
; A concrete function's body follows the wrapper as a sibling.
(function_signature name: (identifier) @name) @definition.function
[(getter_signature name: (identifier) @name)
 (setter_signature name: (identifier) @name)] @definition.property
(operator_signature (binary_operator) @name) @definition.method
[(constructor_signature name: (identifier) @name . (formal_parameter_list))
 (constant_constructor_signature name: (identifier) @name . (formal_parameter_list))
 (factory_constructor_signature (identifier) @name . (formal_parameter_list))] @definition.constructor

(annotation name: (identifier) @name) @reference.annotation
(superclass (type_identifier) @name) @reference.extends
(mixins (type_identifier) @name @reference.extends)
(interfaces (type_identifier) @name @reference.implements)
[(new_expression (type_identifier) @name)
 (const_object_expression (type_identifier) @name)] @reference.creation
(selector (argument_part)) @reference.call
(cascade_section (cascade_selector (identifier) @name) . (argument_part)) @reference.call

(formal_parameter (type_identifier) @bind.type name: (identifier) @bind.name)
(declaration (type_identifier) @bind.type
  (initialized_identifier_list (initialized_identifier . (identifier) @bind.member)))
(initialized_variable_definition (type_identifier) @bind.type name: (identifier) @bind.name)
(initialized_variable_definition [(inferred_type) (final_builtin)] . name: (identifier) @bind.name
  value: [(new_expression (type_identifier) @bind.type)
          (const_object_expression (type_identifier) @bind.type)])
(initialized_variable_definition [(inferred_type) (final_builtin)] . name: (identifier) @bind.name
  value: (identifier) @bind.type . value: (selector (argument_part (arguments)))
  (#match? @bind.type "^[A-Z]"))
