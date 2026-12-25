(package (full_ident) @name) @definition.namespace
(import path: (string) @name) @reference.import

[(message (message_name (identifier) @name))
 (group (message_name (identifier) @name))] @definition.struct
(enum (enum_name (identifier) @name)) @definition.enum
(enum_field (identifier) @name) @definition.enum_member
(service (service_name (identifier) @name)) @definition.interface
(rpc (rpc_name (identifier) @name)) @definition.method
[(field (identifier) @name)
 (map_field (identifier) @name)
 (oneof_field (identifier) @name)] @definition.field
(oneof (identifier) @name) @definition.oneof

; Keep the package on qualified references, including RPC parameters.
(message_or_enum_type) @name @reference.type
(extend (full_ident) @name @reference.type)
