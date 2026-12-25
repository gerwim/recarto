(protocol_declaration . (identifier) @name) @definition.interface
(class_interface . (identifier) @name) @definition.class
(class_implementation . (identifier) @name) @definition.impl
(class_interface superclass: (identifier) @name) @reference.extends
(class_interface (parameterized_arguments (type_name (type_identifier) @name @reference.implements)))
(property_declaration (struct_declaration (struct_declarator (identifier) @name))) @definition.property
(method_definition (method_type) . (identifier) @name) @definition.method
(method_declaration (method_type) . (identifier) @name) @definition.declaration
(message_expression receiver: (_) @recv . method: (identifier) @name) @reference.call
(parameter_declaration type: (_) @bind.type declarator: (_) @bind.name)
(declaration type: (_) @bind.type declarator: (_) @bind.name)
