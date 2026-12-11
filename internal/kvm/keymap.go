package kvm

// WinVK holds a Windows Virtual-Key code and whether it requires KEYEVENTF_EXTENDEDKEY.
type WinVK struct {
	VK       uint16
	Extended bool
}

const (
	vkBack       = 0x08
	vkTab        = 0x09
	vkClear      = 0x0C
	vkReturn     = 0x0D
	vkCapital    = 0x14
	vkEscape     = 0x1B
	vkSpace      = 0x20
	vkPrior      = 0x21
	vkNext       = 0x22
	vkEnd        = 0x23
	vkHome       = 0x24
	vkLeft       = 0x25
	vkUp         = 0x26
	vkRight      = 0x27
	vkDown       = 0x28
	vkSnapshot   = 0x2C
	vkInsert     = 0x2D
	vkDelete     = 0x2E
	vkLWin       = 0x5B
	vkRWin       = 0x5C
	vkNumpad0    = 0x60
	vkNumpad1    = 0x61
	vkNumpad2    = 0x62
	vkNumpad3    = 0x63
	vkNumpad4    = 0x64
	vkNumpad5    = 0x65
	vkNumpad6    = 0x66
	vkNumpad7    = 0x67
	vkNumpad8    = 0x68
	vkNumpad9    = 0x69
	vkMultiply   = 0x6A
	vkAdd        = 0x6B
	vkSubtract   = 0x6D
	vkDecimal    = 0x6E
	vkDivide     = 0x6F
	vkF1         = 0x70
	vkF2         = 0x71
	vkF3         = 0x72
	vkF4         = 0x73
	vkF5         = 0x74
	vkF6         = 0x75
	vkF7         = 0x76
	vkF8         = 0x77
	vkF9         = 0x78
	vkF10        = 0x79
	vkF11        = 0x7A
	vkF12        = 0x7B
	vkF13        = 0x7C
	vkF14        = 0x7D
	vkF15        = 0x7E
	vkF16        = 0x7F
	vkF17        = 0x80
	vkF18        = 0x81
	vkF19        = 0x82
	vkF20        = 0x83
	vkNumLock    = 0x90
	vkLShift     = 0xA0
	vkRShift     = 0xA1
	vkLControl   = 0xA2
	vkRControl   = 0xA3
	vkLMenu      = 0xA4
	vkRMenu      = 0xA5
	vkVolumeMute = 0xAD
	vkVolumeDown = 0xAE
	vkVolumeUp   = 0xAF
	vkOem1       = 0xBA // ;:
	vkOemPlus    = 0xBB // =+
	vkOemComma   = 0xBC // ,<
	vkOemMinus   = 0xBD // -_
	vkOemPeriod  = 0xBE // .>
	vkOem2       = 0xBF // /?
	vkOem3       = 0xC0 // `~
	vkOem4       = 0xDB // [{
	vkOem5       = 0xDC // \|
	vkOem6       = 0xDD // ]}
	vkOem7       = 0xDE // '"
	vkOem102     = 0xE2 // ISO section
)

// MapMacKeyToWin translates a macOS CGKeyCode (Events.h) to a Windows Virtual-Key.
// When macHabit is true:
//   - Mac Command (⌘) -> Win Ctrl (so ⌘C/V/X/A/Z/F/S/T/W/R work natively on Windows)
//   - Mac Option  (⌥) -> Win Alt  (so ⌥Tab switches Windows apps)
//   - Mac Control (^) -> Win Super/Win key
func MapMacKeyToWin(macKeyCode uint16, macHabit bool) (WinVK, bool) {
	switch macKeyCode {
	// Modifiers
	case 0x37: // Left Command
		if macHabit {
			return WinVK{VK: vkLControl}, true
		}
		return WinVK{VK: vkLWin, Extended: true}, true
	case 0x36: // Right Command
		if macHabit {
			return WinVK{VK: vkRControl, Extended: true}, true
		}
		return WinVK{VK: vkRWin, Extended: true}, true
	case 0x38: // Left Shift
		return WinVK{VK: vkLShift}, true
	case 0x3C: // Right Shift
		return WinVK{VK: vkRShift}, true
	case 0x3A: // Left Option
		return WinVK{VK: vkLMenu}, true
	case 0x3D: // Right Option
		return WinVK{VK: vkRMenu, Extended: true}, true
	case 0x3B: // Left Control
		if macHabit {
			return WinVK{VK: vkLWin, Extended: true}, true
		}
		return WinVK{VK: vkLControl}, true
	case 0x3E: // Right Control
		if macHabit {
			return WinVK{VK: vkRWin, Extended: true}, true
		}
		return WinVK{VK: vkRControl, Extended: true}, true
	case 0x39: // Caps Lock
		return WinVK{VK: vkCapital}, true

	// Letters
	case 0x00:
		return WinVK{VK: 'A'}, true
	case 0x01:
		return WinVK{VK: 'S'}, true
	case 0x02:
		return WinVK{VK: 'D'}, true
	case 0x03:
		return WinVK{VK: 'F'}, true
	case 0x04:
		return WinVK{VK: 'H'}, true
	case 0x05:
		return WinVK{VK: 'G'}, true
	case 0x06:
		return WinVK{VK: 'Z'}, true
	case 0x07:
		return WinVK{VK: 'X'}, true
	case 0x08:
		return WinVK{VK: 'C'}, true
	case 0x09:
		return WinVK{VK: 'V'}, true
	case 0x0B:
		return WinVK{VK: 'B'}, true
	case 0x0C:
		return WinVK{VK: 'Q'}, true
	case 0x0D:
		return WinVK{VK: 'W'}, true
	case 0x0E:
		return WinVK{VK: 'E'}, true
	case 0x0F:
		return WinVK{VK: 'R'}, true
	case 0x10:
		return WinVK{VK: 'Y'}, true
	case 0x11:
		return WinVK{VK: 'T'}, true
	case 0x1F:
		return WinVK{VK: 'O'}, true
	case 0x20:
		return WinVK{VK: 'U'}, true
	case 0x22:
		return WinVK{VK: 'I'}, true
	case 0x23:
		return WinVK{VK: 'P'}, true
	case 0x25:
		return WinVK{VK: 'L'}, true
	case 0x26:
		return WinVK{VK: 'J'}, true
	case 0x28:
		return WinVK{VK: 'K'}, true
	case 0x2D:
		return WinVK{VK: 'N'}, true
	case 0x2E:
		return WinVK{VK: 'M'}, true

	// Top-row Digits & Symbols
	case 0x12:
		return WinVK{VK: '1'}, true
	case 0x13:
		return WinVK{VK: '2'}, true
	case 0x14:
		return WinVK{VK: '3'}, true
	case 0x15:
		return WinVK{VK: '4'}, true
	case 0x17:
		return WinVK{VK: '5'}, true
	case 0x16:
		return WinVK{VK: '6'}, true
	case 0x1A:
		return WinVK{VK: '7'}, true
	case 0x1C:
		return WinVK{VK: '8'}, true
	case 0x19:
		return WinVK{VK: '9'}, true
	case 0x1D:
		return WinVK{VK: '0'}, true
	case 0x18:
		return WinVK{VK: vkOemPlus}, true
	case 0x1B:
		return WinVK{VK: vkOemMinus}, true
	case 0x1E:
		return WinVK{VK: vkOem6}, true
	case 0x21:
		return WinVK{VK: vkOem4}, true
	case 0x27:
		return WinVK{VK: vkOem7}, true
	case 0x29:
		return WinVK{VK: vkOem1}, true
	case 0x2A:
		return WinVK{VK: vkOem5}, true
	case 0x2B:
		return WinVK{VK: vkOemComma}, true
	case 0x2C:
		return WinVK{VK: vkOem2}, true
	case 0x2F:
		return WinVK{VK: vkOemPeriod}, true
	case 0x32:
		return WinVK{VK: vkOem3}, true
	case 0x0A:
		return WinVK{VK: vkOem102}, true

	// Editing & Control
	case 0x24:
		return WinVK{VK: vkReturn}, true
	case 0x30:
		return WinVK{VK: vkTab}, true
	case 0x31:
		return WinVK{VK: vkSpace}, true
	case 0x33:
		return WinVK{VK: vkBack}, true
	case 0x35:
		return WinVK{VK: vkEscape}, true
	case 0x72:
		return WinVK{VK: vkInsert, Extended: true}, true
	case 0x73:
		return WinVK{VK: vkHome, Extended: true}, true
	case 0x74:
		return WinVK{VK: vkPrior, Extended: true}, true
	case 0x75:
		return WinVK{VK: vkDelete, Extended: true}, true
	case 0x77:
		return WinVK{VK: vkEnd, Extended: true}, true
	case 0x79:
		return WinVK{VK: vkNext, Extended: true}, true

	// Arrow Keys
	case 0x7B:
		return WinVK{VK: vkLeft, Extended: true}, true
	case 0x7C:
		return WinVK{VK: vkRight, Extended: true}, true
	case 0x7D:
		return WinVK{VK: vkDown, Extended: true}, true
	case 0x7E:
		return WinVK{VK: vkUp, Extended: true}, true

	// Function Keys
	case 0x7A:
		return WinVK{VK: vkF1}, true
	case 0x78:
		return WinVK{VK: vkF2}, true
	case 0x63:
		return WinVK{VK: vkF3}, true
	case 0x76:
		return WinVK{VK: vkF4}, true
	case 0x60:
		return WinVK{VK: vkF5}, true
	case 0x61:
		return WinVK{VK: vkF6}, true
	case 0x62:
		return WinVK{VK: vkF7}, true
	case 0x64:
		return WinVK{VK: vkF8}, true
	case 0x65:
		return WinVK{VK: vkF9}, true
	case 0x6D:
		return WinVK{VK: vkF10}, true
	case 0x67:
		return WinVK{VK: vkF11}, true
	case 0x6F:
		return WinVK{VK: vkF12}, true
	case 0x69:
		return WinVK{VK: vkSnapshot, Extended: true}, true // F13 -> PrintScreen
	case 0x6B:
		return WinVK{VK: vkF14}, true
	case 0x71:
		return WinVK{VK: vkF15}, true
	case 0x6A:
		return WinVK{VK: vkF16}, true
	case 0x40:
		return WinVK{VK: vkF17}, true
	case 0x4F:
		return WinVK{VK: vkF18}, true
	case 0x50:
		return WinVK{VK: vkF19}, true
	case 0x5A:
		return WinVK{VK: vkF20}, true

	// Volume Keys
	case 0x48:
		return WinVK{VK: vkVolumeUp, Extended: true}, true
	case 0x49:
		return WinVK{VK: vkVolumeDown, Extended: true}, true
	case 0x4A:
		return WinVK{VK: vkVolumeMute, Extended: true}, true

	// Keypad
	case 0x41:
		return WinVK{VK: vkDecimal}, true
	case 0x43:
		return WinVK{VK: vkMultiply}, true
	case 0x45:
		return WinVK{VK: vkAdd}, true
	case 0x47:
		return WinVK{VK: vkNumLock, Extended: true}, true
	case 0x4B:
		return WinVK{VK: vkDivide, Extended: true}, true
	case 0x4C:
		return WinVK{VK: vkReturn, Extended: true}, true
	case 0x4E:
		return WinVK{VK: vkSubtract}, true
	case 0x52:
		return WinVK{VK: vkNumpad0}, true
	case 0x53:
		return WinVK{VK: vkNumpad1}, true
	case 0x54:
		return WinVK{VK: vkNumpad2}, true
	case 0x55:
		return WinVK{VK: vkNumpad3}, true
	case 0x56:
		return WinVK{VK: vkNumpad4}, true
	case 0x57:
		return WinVK{VK: vkNumpad5}, true
	case 0x58:
		return WinVK{VK: vkNumpad6}, true
	case 0x59:
		return WinVK{VK: vkNumpad7}, true
	case 0x5B:
		return WinVK{VK: vkNumpad8}, true
	case 0x5C:
		return WinVK{VK: vkNumpad9}, true
	}
	return WinVK{}, false
}
