export type InputKind =
  | 'mouse_move'
  | 'mouse_button'
  | 'mouse_wheel'
  | 'key_down'
  | 'key_up'
  | 'type_text'
  | 'release_all'
  /** Asks a Windows host's remote unlock service for Ctrl+Alt+Del. No other fields. */
  | 'secure_attention';

export type MouseButton = 'left' | 'middle' | 'right' | 'back' | 'forward';

export interface InputEvent {
  kind: InputKind;
  target_id?: string;
  display_id?: string;
  x?: number;
  y?: number;
  button?: MouseButton;
  pressed?: boolean;
  delta_x?: number;
  delta_y?: number;
  hid_code?: number;
  modifiers?: string[];
  text?: string;
}
