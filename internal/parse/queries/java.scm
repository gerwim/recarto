(package_declaration [(identifier) (scoped_identifier)] @name) @definition.namespace
(import_declaration (scoped_identifier name: (identifier) @name) .) @reference.import

(class_declaration name: (identifier) @name) @definition.class
(interface_declaration name: (identifier) @name) @definition.interface
(annotation_type_declaration name: (identifier) @name) @definition.interface
(annotation_type_element_declaration name: (identifier) @name) @definition.method
(record_declaration name: (identifier) @name) @definition.record
(enum_declaration name: (identifier) @name) @definition.enum
(enum_constant name: (identifier) @name) @definition.enum_member
(method_declaration name: (identifier) @name) @definition.method
(constructor_declaration name: (identifier) @name) @definition.constructor
(compact_constructor_declaration name: (identifier) @name) @definition.constructor

; Split the receiver forms explicitly. An optional object capture can
; otherwise emit a second, bare invocation for a qualified call.
(method_invocation !object name: (identifier) @name) @reference.call
(method_invocation object: (_) @recv name: (identifier) @name) @reference.call
(object_creation_expression type: (_) @type.name) @reference.creation
(superclass (_) @type.name) @reference.extends
(super_interfaces (type_list (_) @type.name @reference.implements))
(extends_interfaces (type_list (_) @type.name @reference.extends))
[(annotation name: [(identifier) @name (scoped_identifier name: (identifier) @name)])
 (marker_annotation name: [(identifier) @name (scoped_identifier name: (identifier) @name)])] @reference.annotation

(formal_parameter type: (_) @bind.type name: (identifier) @bind.name)
(enhanced_for_statement type: (_) @bind.type name: (identifier) @bind.name)
(field_declaration type: (_) @bind.type declarator: (variable_declarator name: (identifier) @bind.name))
(local_variable_declaration type: (_) @bind.type declarator: (variable_declarator name: (identifier) @bind.name))
(local_variable_declaration type: (type_identifier) @_var
  declarator: (variable_declarator name: (identifier) @bind.name
    value: (object_creation_expression type: (_) @bind.type))
  (#eq? @_var "var"))
