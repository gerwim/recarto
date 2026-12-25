(namespace_definition name: (namespace_name) @name) @definition.namespace
(class_declaration name: (name) @name) @definition.class
(interface_declaration name: (name) @name) @definition.interface
(trait_declaration name: (name) @name) @definition.trait
(enum_declaration name: (name) @name) @definition.enum
(enum_case name: (name) @name) @definition.enum_member
(function_definition name: (name) @name) @definition.function
(method_declaration name: (name) @name) @definition.method
(property_declaration (property_element name: (variable_name (name) @name))) @definition.property

; Capture the imported spelling before any 'as Alias'. Grouped imports
; also contain namespace_use_clause nodes.
(namespace_use_clause . [(name) @name (qualified_name (name) @name)]) @reference.import
(base_clause [(name) @name (qualified_name (name) @name) (relative_name (name) @name)] @reference.extends)
(class_interface_clause [(name) @name (qualified_name (name) @name) (relative_name (name) @name)] @reference.implements)
(use_declaration [(name) @name (qualified_name (name) @name) (relative_name (name) @name)]) @reference.extends
(attribute [(name) @name (qualified_name (name) @name) (relative_name (name) @name)]) @reference.annotation

; Variable function and class names are dynamic. A literal name here is
; safe to resolve, whereas the variable's spelling would target a namesake.
(object_creation_expression [(name) @name (qualified_name (name) @name)]) @reference.creation
(function_call_expression function: [(name) @name (qualified_name (name) @name)]) @reference.call
(scoped_call_expression scope: (_) @recv name: (name) @name) @reference.call
[(member_call_expression object: (_) @recv name: (name) @name)
 (nullsafe_member_call_expression object: (_) @recv name: (name) @name)] @reference.call

(simple_parameter type: (_) @bind.type name: (variable_name) @bind.name)
(property_promotion_parameter type: (_) @bind.type name: (variable_name) @bind.name)
(property_promotion_parameter type: (_) @bind.type name: (variable_name (name) @bind.this))
(property_declaration type: (_) @bind.type (property_element name: (variable_name (name) @bind.this)))
(assignment_expression left: (variable_name) @bind.name
  right: (object_creation_expression [(name) (qualified_name) (relative_name)] @bind.type))
