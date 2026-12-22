(module_definition name: (identifier) @name) @definition.module
(struct_definition (type_head) @name) @definition.struct
[(abstract_definition (type_head) @name)
 (primitive_definition (type_head) @name)] @definition.type
(type_head (binary_expression (operator) @_op . (_) @type.name
  (#eq? @_op "<:"))) @reference.extends
(function_definition (signature) @name) @definition.function
(macro_definition (signature) @name) @definition.macro
(assignment . [(call_expression) (where_expression) (typed_expression)] @name) @definition.function

(call_expression . [
  (identifier) @name
  (field_expression value: (_) @recv . (identifier) @name)
]) @reference.call
(macrocall_expression (macro_identifier (identifier) @name)) @reference.macro
[(import_statement [(identifier) (import_path)] @name)
 (using_statement [(identifier) (import_path)] @name)
 (selected_import [(identifier) (import_path)] @name)] @reference.import
