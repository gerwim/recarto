(function_statement (function_name) @name) @definition.function
(class_statement . (simple_name) @name) @definition.class
(class_statement . (simple_name) . (simple_name) @name) @reference.extends
(class_method_definition (simple_name) @name) @definition.method
(class_property_definition (variable) @name) @definition.property
(enum_statement . (simple_name) @name) @definition.enum
(enum_member (simple_name) @name) @definition.enum_member

(command command_name: (command_name) @name) @reference.call
; The pinned grammar uses the spelling "invokation_expression".
(invokation_expression . [(variable) (type_literal)] @recv
  (member_name (simple_name) @name)) @reference.call
(script_parameter (attribute_list (attribute (type_literal (type_spec) @bind.type)))
  (variable) @bind.name)
(class_method_parameter (type_literal (type_spec) @bind.type) (variable) @bind.name)
