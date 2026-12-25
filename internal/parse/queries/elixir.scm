(call target: (identifier) @_def
  (arguments . (alias) @name)
  (#eq? @_def "defmodule")) @definition.module
(call target: (identifier) @_def
  (arguments . (alias) @name)
  (#eq? @_def "defprotocol")) @definition.trait
(call target: (identifier) @_def
  (arguments (keywords (pair key: (keyword) @_key value: (alias) @name)))
  (#eq? @_def "defimpl") (#match? @_key "^for:")) @definition.impl
(call target: (identifier) @_def
  (arguments . (alias) @name)
  (#eq? @_def "defimpl")) @reference.implements

(call target: (identifier) @_def
  (arguments . [
    (identifier) @name
    (call target: (identifier) @name)
    (binary_operator left: (call target: (identifier) @name) operator: "when")
  ])
  (#any-of? @_def "def" "defp" "defdelegate" "defguard" "defguardp" "defmacro" "defmacrop" "defn" "defnp")
) @definition.function

(call target: (identifier) @_import
  (arguments . (alias) @name)
  (#any-of? @_import "require" "alias" "import" "use")) @reference.import

(call target: (identifier) @name
  (#not-any-of? @name "def" "defp" "defdelegate" "defguard" "defguardp" "defmacro" "defmacrop" "defn" "defnp"
    "defmodule" "defprotocol" "defimpl" "defstruct" "defexception" "defoverridable"
    "alias" "case" "cond" "else" "for" "if" "import" "quote" "raise" "receive" "require"
    "reraise" "super" "throw" "try" "unless" "unquote" "unquote_splicing" "use" "with")) @reference.call
(call target: (dot left: (_) @recv right: (identifier) @name)) @reference.call
(binary_operator operator: "|>" right: (identifier) @name @reference.call)
