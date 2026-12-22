(header module: (module) @name) @definition.module
(import module: (module) @name) @reference.import
[(type_synonym name: (name) @name)
 (newtype name: (name) @name)
 (data_type name: (name) @name)] @definition.type
(data_constructor constructor: (prefix name: (constructor) @name)) @definition.constructor
(newtype_constructor name: (constructor) @name) @definition.constructor
(class name: (name) @name) @definition.trait
(class_declarations (signature name: (variable) @name) @definition.method)
(instance patterns: (type_patterns . (name) @name)) @definition.impl
(instance name: (name) @name) @reference.implements
(function name: (variable) @name) @definition.function
(declarations (bind name: (variable) @name) @definition.binding)

; A multi-argument application has nested apply nodes. Only its innermost
; application has a named function, giving one edge per invocation.
(apply function: [
  (variable) @name
  (qualified module: (module) @recv id: (variable) @name)
]) @reference.call
