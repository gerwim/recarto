(object_type_definition (name) @name) @definition.type
(interface_type_definition (name) @name) @definition.interface
(enum_type_definition (name) @name) @definition.enum
(union_type_definition (name) @name) @definition.type
(scalar_type_definition (name) @name) @definition.type
(input_object_type_definition (name) @name) @definition.type
(enum_value_definition (enum_value (name) @name)) @definition.enum_member
(field_definition (name) @name) @definition.field
(input_fields_definition (input_value_definition (name) @name) @definition.field)
(directive_definition (name) @name) @definition.directive

(operation_definition (operation_type) @type.name (name) @name) @definition.operation
(fragment_definition (fragment_name (name) @name)) @definition.fragment
(fragment_spread (fragment_name (name) @name)) @reference.fragment
; A selection has no static receiver without schema-aware field traversal.
; Keep named types (including nested lists) and spreads as concrete links.
(named_type (name) @name) @reference.type
(directive (name) @name) @reference.directive
