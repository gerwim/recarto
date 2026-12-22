(struct_item name: (type_identifier) @name) @definition.struct
(union_item name: (type_identifier) @name) @definition.struct
(enum_item name: (type_identifier) @name) @definition.enum
(enum_variant name: (identifier) @name) @definition.enum_member
[(type_item name: (type_identifier) @name)
 (associated_type name: (type_identifier) @name)] @definition.type
(trait_item name: (type_identifier) @name) @definition.trait
(macro_definition name: (identifier) @name) @definition.macro
(const_item name: (identifier) @name (#not-eq? @name "_")) @definition.constant
(static_item name: (identifier) @name) @definition.static
; only inline modules: `mod m;` just points at another file and encloses nothing
(mod_item name: (identifier) @name body: (declaration_list)) @definition.module

; an impl block is a symbol named after the implementing type, so its methods
; nest under it (qualified name Type.method) and the `impl Trait for Type`
; extends edge below has a source node for impls and interface dispatch
(impl_item type: (_) @name) @definition.impl

; A free function can be a signature with no body (e.g. compiler intrinsics).
; Only functions inside an impl or trait are methods. Listing the contexts
; explicitly keeps signatures and definitions from being captured twice.
(source_file [
  (function_item name: (identifier) @name)
  (function_signature_item name: (identifier) @name)
] @definition.function)
(mod_item body: (declaration_list [
  (function_item name: (identifier) @name)
  (function_signature_item name: (identifier) @name)
] @definition.function))
(block (function_item name: (identifier) @name) @definition.function)
(foreign_mod_item body: (declaration_list (function_signature_item name: (identifier) @name) @definition.function))
(impl_item body: (declaration_list (function_item name: (identifier) @name) @definition.method))
(trait_item body: (declaration_list [
  (function_item name: (identifier) @name)
  (function_signature_item name: (identifier) @name)
] @definition.method))

; calls: f(), x.m(), Type::f() / Self::f() / module::f() (receiver = last path
; segment, so Circle::new binds to Circle.new), and their turbofish forms
(call_expression function: [
  (identifier) @name
  (field_expression value: (_) @recv field: (field_identifier) @name)
  (scoped_identifier path: (_) @recv.type name: (identifier) @name)
  (generic_function function: [
    (identifier) @name
    (field_expression value: (_) @recv field: (field_identifier) @name)
    (scoped_identifier path: (_) @recv.type name: (identifier) @name)
  ])
]) @reference.call

; A macro invocation resolves to its definition. Scan its token tree
; separately for calls in macro arguments, including nested groups.
(macro_invocation macro: [
  (identifier) @name
  (scoped_identifier name: (identifier) @name)
] (token_tree) @macro.args) @reference.macro

; use declarations emit the imported item's name, so the edge resolves to it
(use_declaration argument: (identifier) @name) @reference.import
(use_declaration argument: (scoped_identifier name: (identifier) @name)) @reference.import
(use_as_clause path: [(identifier) @name (scoped_identifier name: (identifier) @name)]) @reference.import
(use_list [(identifier) @name (scoped_identifier name: (identifier) @name)] @reference.import)

; `impl Trait for Type` and supertraits `trait A: B` are extends edges: the
; edge impls and interface dispatch read. Negative impls remain references.
(impl_item trait: [
  (type_identifier) @name
  (scoped_type_identifier name: (type_identifier) @name)
  (generic_type type: [(type_identifier) @name (scoped_type_identifier name: (type_identifier) @name)])
]) @reference.extends
(trait_item bounds: (trait_bounds [
  (type_identifier) @name
  (scoped_type_identifier name: (type_identifier) @name)
  (generic_type type: [(type_identifier) @name (scoped_type_identifier name: (type_identifier) @name)])
])) @reference.extends

; attributes: #[test], #[tokio::main], and each derive in #[derive(Debug, Clone)].
; They precede the item as siblings; ParseFile widens the item's span over them.
(attribute_item (attribute [(identifier) @name (scoped_identifier name: (identifier) @name)])) @reference.annotation
(attribute_item (attribute (identifier) @_derive arguments: (token_tree (identifier) @name)) (#eq? @_derive "derive")) @reference.derive

; rustType handles qualification, references, generic arguments and trait
; objects in every type position. An explicit type beats inference from a value.
[(parameter pattern: (identifier) @bind.name type: (_) @bind.type)
 (let_declaration pattern: (identifier) @bind.local type: (_) @bind.type)]
(let_declaration !type pattern: (identifier) @bind.local
  value: [(struct_expression) (call_expression) (reference_expression)] @bind.type)
(impl_item type: (_) @bind.type body: (declaration_list) @bind.self)
(trait_item name: (type_identifier) @bind.type body: (declaration_list) @bind.self)

; Bounds and aliases may follow their uses. Defer substitution until all
; scopes have been visited (e.g. fn run<T>(s: T) where T: Reader).
[(type_parameter name: (type_identifier) @rust.bound bounds: (trait_bounds (_) @bind.type))
 (where_predicate left: (type_identifier) @rust.bound bounds: (trait_bounds (_) @bind.type))]
(use_as_clause path: (_) @bind.type alias: (identifier) @rust.alias)
