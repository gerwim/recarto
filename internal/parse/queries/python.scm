(class_definition name: (identifier) @name) @definition.class
; a def whose nearest enclosing def/class is a class is a method; ParseFile
; reclassifies it (the blocks between them are out of a pattern's reach)
(function_definition name: (identifier) @name) @definition.function
; PEP 695 aliases: type Alias = ..., type Pair[T] = ...
(type_alias_statement left: (type [(identifier) @name (generic_type (identifier) @name)])) @definition.type

; calls: f() and recv.m(), the receiver being the object expression's text
; (ParseFile writes super(C, self) as super(), which binds through the class's bases)
(call function: (identifier) @name) @reference.call
(call function: (attribute object: (_) @recv attribute: (identifier) @name)) @reference.call

; imports, one edge per name: `import a.b` names the module, `from m import X as Y`
; names X and carries m, so the edge resolves to m's X. ParseFile also records
; what each import binds, to tell where a base class comes from.
(import_statement name: [
  (dotted_name) @name
  (aliased_import name: (dotted_name) @name alias: (identifier) @import.alias)] @reference.import)
(import_from_statement module_name: (_) @import.from name: [
  (dotted_name) @name
  (aliased_import name: (dotted_name) @name alias: (identifier) @import.alias)] @reference.import)

; positional bases of `class C(Base, mod.Base, Generic[T], metaclass=M)`; a keyword
; argument is not a base. ParseFile names an imported alias's real class and the
; module a base comes from.
(class_definition superclasses: (argument_list [
  (identifier) @name
  (attribute attribute: (identifier) @name)
  (subscript value: [(identifier) @name (attribute attribute: (identifier) @name)])
] @reference.extends))

; decorators: @d, @m.d, @d(...), @m.d(...). They precede the def/class inside a
; decorated_definition; ParseFile widens the symbol's span over them.
(decorator [
  (identifier) @name
  (attribute attribute: (identifier) @name)
  (call function: [(identifier) @name (attribute attribute: (identifier) @name)])
]) @reference.annotation

; type bindings. Typed parameters, typed defaults and annotated assignments are
; the only nodes with a type: field, each naming its target first, so ONE pattern
; covers them and their type shapes cannot drift: T, m.T, "T", T[..], m.T[..],
; Optional[T], m.Optional[T], T | None. `self.x: T` and a class-level `x: T` type
; the attribute self.x for the whole class (ParseFile scopes them).
(_ . [
  (identifier) @bind.name
  (attribute object: (identifier) @_self attribute: (identifier) @bind.attr)
] type: (type) @bind.type (#eq? @_self "self"))
; x = T(..) and self.x = T(..) for a CapWords callee (a class, by PEP 8)
(assignment !type left: [
  (identifier) @bind.name
  (attribute object: (identifier) @_self attribute: (identifier) @bind.attr)
] right: (call function: [(identifier) @bind.type (attribute attribute: (identifier) @bind.type)])
  (#eq? @_self "self"))
; self.x = param: the attribute takes the parameter's annotated type (ParseFile)
(assignment !type left: (attribute object: (identifier) @_self attribute: (identifier) @bind.attr)
  right: (identifier) @bind.from (#eq? @_self "self"))
; a method's first parameter, self or cls, is its class (scoped to the method);
; ParseFile names the class by the rule that makes the def a method, so a def
; under a class-body if or try counts too
(function_definition parameters: (parameters . [(identifier) @bind.recv (typed_parameter . (identifier) @bind.recv)])
  (#any-of? @bind.recv "self" "cls"))

; Names that can mask a module-level function or import. Walk binding
; patterns only, excluding initializer expressions and parameter types.
(parameters) @python.binding
(lambda_parameters) @python.binding
(assignment left: (_) @python.binding)
(augmented_assignment left: (_) @python.binding)
(named_expression name: (_) @python.binding)
(for_statement left: (_) @python.binding)
(for_in_clause left: (_) @python.binding)
(as_pattern alias: (_) @python.binding)
(case_clause (case_pattern) @python.binding)
(delete_statement) @python.binding
(wildcard_import) @python.binding
(global_statement) @python.binding
(nonlocal_statement) @python.binding
