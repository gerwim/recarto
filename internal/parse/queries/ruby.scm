(module name: [(constant) (scope_resolution)] @name) @definition.module
(class name: [(constant) (scope_resolution)] @name) @definition.class
(singleton_class value: [(constant) (scope_resolution)] @name) @definition.class
[(method name: (_) @name)
 (singleton_method name: (_) @name)
 (alias name: (_) @name)] @definition.method

(superclass [(constant) @name (scope_resolution name: (constant) @name)]) @reference.extends
(call !receiver method: (identifier) @name) @reference.call
(call receiver: (_) @recv method: (identifier) @name) @reference.call

(assignment left: [(identifier) (instance_variable)] @bind.name
  right: (call receiver: [(constant) (scope_resolution)] @bind.type method: (identifier) @_ctor)
  (#eq? @_ctor "new"))
