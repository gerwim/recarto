(import_declaration (identifier) @name) @reference.import
(class_declaration name: [(type_identifier) (user_type)] @name) @definition.class
(protocol_declaration name: (type_identifier) @name) @definition.interface
(typealias_declaration name: (type_identifier) @name) @definition.type
(enum_entry name: (simple_identifier) @name @definition.enum_member)
(function_declaration name: (simple_identifier) @name) @definition.function
(protocol_body (protocol_function_declaration name: (simple_identifier) @name) @definition.method)
(init_declaration "init" @name) @definition.constructor
(deinit_declaration "deinit" @name) @definition.method
(subscript_declaration "subscript" @name) @definition.method
(protocol_property_declaration name: (pattern bound_identifier: (simple_identifier) @name)) @definition.property
[(class_body (property_declaration name: (pattern bound_identifier: (simple_identifier) @name)) @definition.property)
 (enum_class_body (property_declaration name: (pattern bound_identifier: (simple_identifier) @name)) @definition.property)]

(inheritance_specifier inherits_from: (user_type) @type.name) @reference.extends
(attribute (user_type) @type.name) @reference.annotation
(constructor_expression constructed_type: (user_type) @type.name) @reference.creation
(call_expression . [
  (simple_identifier) @name
  (navigation_expression target: (_) @recv suffix: (navigation_suffix suffix: (simple_identifier) @name))
]) @reference.call

(parameter name: (simple_identifier) @bind.name [(user_type) (optional_type)] @bind.type)
(property_declaration name: (pattern bound_identifier: (simple_identifier) @bind.name)
  (type_annotation [(user_type) (optional_type)] @bind.type))
(property_declaration name: (pattern bound_identifier: (simple_identifier) @bind.name)
  value: (constructor_expression constructed_type: (user_type) @bind.type))
(property_declaration name: (pattern bound_identifier: (simple_identifier) @bind.name)
  value: (call_expression . (simple_identifier) @bind.type)
  (#match? @bind.type "^[A-Z]"))
