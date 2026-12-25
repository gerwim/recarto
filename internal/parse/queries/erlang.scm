(module_attribute name: (atom) @name) @definition.module
(fun_decl clause: (function_clause name: (atom) @name)) @definition.function
(record_decl name: (atom) @name) @definition.record
[(type_alias name: (type_name name: (atom) @name))
 (opaque name: (type_name name: (atom) @name))] @definition.type
(pp_define lhs: (macro_lhs name: [(var) (atom)] @name)) @definition.macro

[(pp_include file: (string) @name)
 (pp_include_lib file: (string) @name)] @reference.import
(macro_call_expr name: [(var) (atom)] @name) @reference.macro
; Erlang's grammar also uses call for types in -spec and -type. The
; extractor checks the surrounding form before emitting a runtime call.
(call expr: (atom) @name) @reference.call
(call expr: (remote
  module: (remote_module module: (atom) @recv)
  fun: (atom) @name)) @reference.call
