// Stand-ins for the Yjs collaboration modules the drag handle imports. The
// editor does not use real-time collaboration, so these paths never run;
// stubbing them keeps ~110 KiB of Yjs out of the bundle.
import { PluginKey } from '@tiptap/pm/state'

export const ySyncPluginKey = new PluginKey('y-sync-unused')
export const absolutePositionToRelativePosition = () => null
export const relativePositionToAbsolutePosition = () => null
export const isChangeOrigin = () => false
