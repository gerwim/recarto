(function_signature name: (identifier) @name) @definition.function
(method_signature name: (property_identifier) @name) @definition.method
(abstract_method_signature name: (property_identifier) @name) @definition.method
(public_field_definition name: [(property_identifier) (private_property_identifier)] @name
  value: [(arrow_function) (function_expression) (generator_function)]) @definition.method
(abstract_class_declaration name: (type_identifier) @name) @definition.class
(interface_declaration name: (type_identifier) @name) @definition.interface
(enum_declaration name: (identifier) @name) @definition.enum
(type_alias_declaration name: (type_identifier) @name) @definition.type
(internal_module name: (_) @name) @definition.namespace
(module name: (_) @name) @definition.namespace

(class_heritage (extends_clause value: (identifier) @name)) @reference.extends
(class_heritage (extends_clause value: (member_expression object: (_) @recv property: (property_identifier) @name))) @reference.extends
(implements_clause [
  (type_identifier) @name
  (nested_type_identifier module: (_) @recv name: (type_identifier) @name)
  (generic_type name: [(type_identifier) @name (nested_type_identifier module: (_) @recv name: (type_identifier) @name)])
]) @reference.implements
(extends_type_clause type: [
  (type_identifier) @name
  (nested_type_identifier module: (_) @recv name: (type_identifier) @name)
  (generic_type name: [(type_identifier) @name (nested_type_identifier module: (_) @recv name: (type_identifier) @name)])
]) @reference.extends

; Do not infer more from a generic than the outer type. A method of
; Repository<Item> belongs to Repository, not Item.
[
  (required_parameter pattern: (identifier) @bind.name type: (type_annotation) @bind.type)
  (optional_parameter pattern: (identifier) @bind.name type: (type_annotation) @bind.type)
  (variable_declarator name: (identifier) @bind.local type: (type_annotation) @bind.type)
  (public_field_definition name: [(property_identifier) (private_property_identifier)] @bind.this type: (type_annotation) @bind.type)
]

; TypeScript also permits local import aliases inside namespaces.
(import_require_clause (identifier) @web.binding)
(import_alias . (identifier) @web.binding)
