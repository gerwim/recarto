(class_declaration name: (identifier) @name) @definition.class
(interface_declaration name: (identifier) @name) @definition.interface
(struct_declaration name: (identifier) @name) @definition.struct
(record_declaration name: (identifier) @name) @definition.record
(enum_declaration name: (identifier) @name) @definition.enum
(enum_member_declaration name: (identifier) @name) @definition.enum_member
(delegate_declaration name: (identifier) @name) @definition.delegate
(method_declaration name: (identifier) @name) @definition.method
(local_function_statement name: (identifier) @name) @definition.function
(constructor_declaration name: (identifier) @name) @definition.constructor
(property_declaration name: (identifier) @name) @definition.property
(namespace_declaration name: (_) @name) @definition.namespace
(file_scoped_namespace_declaration name: (_) @name) @definition.namespace
; using, using static and using Alias = Target all end in the imported type or namespace.
(using_directive (_) @name .) @reference.import

(invocation_expression function: (member_access_expression expression: _ @recv name: (identifier) @name)) @reference.call
(invocation_expression function: (identifier) @name) @reference.call

; generic invocations: Swap<int>(x) and geo.Swap<int>(x). The callee is a
; generic_name wrapping the identifier, so the identifier-only patterns above
; never match them — without these, a method only ever called with explicit
; type arguments reports "no callers".
(invocation_expression function: (generic_name (identifier) @name)) @reference.call
(invocation_expression function: (member_access_expression expression: _ @recv name: (generic_name (identifier) @name))) @reference.call

; Null-conditional access: service?.Run() and service?.Run<T>().
(invocation_expression function: (conditional_access_expression
  condition: _ @recv
  (member_binding_expression name: [(identifier) @name (generic_name (identifier) @name)]))) @reference.call

; Preserve the type path for qualified construction. A target-typed new()
; gets its type from a variable or property declaration when available.
(object_creation_expression type: (_) @type.name) @reference.creation
(variable_declaration type: (_) @type.name
  (variable_declarator (implicit_object_creation_expression) @reference.creation))
(property_declaration type: (_) @type.name
  value: (implicit_object_creation_expression) @reference.creation)

; base lists: `class C : Base, IFace<T>, Ns.Qualified, Ns.IFace<T>` and the
; record primary-constructor form `record R(...) : Base(args)`. Each base shape
; is a distinct node; a missing shape silently drops the extends edge, so
; impls/hierarchy answers omit real subtypes.
(base_list [(identifier) (generic_name) (qualified_name) (alias_qualified_name)] @type.name) @reference.extends
(base_list (primary_constructor_base_type type: (_) @type.name)) @reference.extends

; attribute (decorator) usages: [ExtendObjectType], [GraphQLName("x")], [System.Obsolete],
; [ExtendObjectType<T>]. The attribute_list nests inside the decorated declaration's
; span, so anchoring the edge on the attribute node attributes it to that symbol.
(attribute name: (_) @type.name) @reference.annotation

; type bindings: field / property / parameter / typed-or-var local / new
(field_declaration (variable_declaration type: (_) @bind.type (variable_declarator name: (identifier) @bind.member)))
(property_declaration type: (_) @bind.type name: (identifier) @bind.member)
(parameter type: (_) @bind.type name: (identifier) @bind.name)
(local_declaration_statement (variable_declaration type: (_) @bind.type (variable_declarator name: (identifier) @bind.local)))
(variable_declaration type: (implicit_type)
  (variable_declarator name: (identifier) @bind.local (object_creation_expression type: (_) @bind.type)))

(foreach_statement type: (_) @bind.type left: (identifier) @bind.local)
[(declaration_pattern type: (_) @bind.type name: (identifier) @bind.local)
 (declaration_expression type: (_) @bind.type name: (identifier) @bind.local)]
