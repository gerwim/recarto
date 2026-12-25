(package_clause name: (package_identifier) @name) @definition.namespace
(import_declaration (identifier) @name .) @reference.import
(class_definition name: (identifier) @name) @definition.class
(object_definition name: (identifier) @name) @definition.class
(trait_definition name: (identifier) @name) @definition.trait
(enum_definition name: (identifier) @name) @definition.enum
[(simple_enum_case name: (identifier) @name)
 (full_enum_case name: (identifier) @name)] @definition.enum_member
(type_definition name: (type_identifier) @name) @definition.type
(given_definition name: (identifier) @name) @definition.binding
[(function_definition name: (identifier) @name)
 (function_declaration name: (identifier) @name)] @definition.function

(extends_clause [(type_identifier) (generic_type) (stable_type_identifier)] @type.name @reference.extends)
(annotation name: (_) @type.name) @reference.annotation
(instance_expression . [(type_identifier) (generic_type) (stable_type_identifier)] @type.name) @reference.creation
(call_expression function: [
  (identifier) @name
  (field_expression value: (_) @recv field: (identifier) @name)
  (generic_function function: [
    (identifier) @name
    (field_expression value: (_) @recv field: (identifier) @name)
  ])
]) @reference.call

(parameter name: (identifier) @bind.name type: (_) @bind.type)
(class_parameter name: (identifier) @bind.name type: (_) @bind.type)
[(val_definition pattern: (identifier) @bind.name type: (_) @bind.type)
 (var_definition pattern: (identifier) @bind.name type: (_) @bind.type)
 (val_declaration name: (identifier) @bind.name type: (_) @bind.type)
 (var_declaration name: (identifier) @bind.name type: (_) @bind.type)]
