// Open modal dialogs (ui/Dialog.svelte), innermost last. Everything outside
// the innermost modal is inert, so toasts render inside it meanwhile.
export const modals = $state<{ stack: symbol[] }>({ stack: [] });
