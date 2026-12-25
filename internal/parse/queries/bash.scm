(function_definition name: (word) @name) @definition.function
; A variable expansion or command substitution can run any command. Only
; literal command words are candidates for a named function.
(command name: (command_name (word) @name)) @reference.call
