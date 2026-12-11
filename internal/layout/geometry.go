package layout

import (
	"desklink/internal/config"
	"math"
)

type Rect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type Display struct {
	ID   int     `json:"id"`
	Main bool    `json:"main"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	W    float64 `json:"w"`
	H    float64 `json:"h"`
}

func (d Display) Rect() Rect {
	return Rect{X: d.X, Y: d.Y, W: d.W, H: d.H}
}

func SelectTargetDisplay(displays []Display, cfg config.ScreenLayout) Display {
	if len(displays) == 0 {
		return Display{ID: 1, Main: true, W: 1920, H: 1080}
	}
	if cfg.TargetID != 0 {
		for _, d := range displays {
			if d.ID == cfg.TargetID {
				return d
			}
		}
	}
	// When TargetID == 0, automatically pick the outermost display in the configured direction
	best := displays[0]
	for _, d := range displays[1:] {
		switch cfg.Side {
		case config.SideTop:
			if d.Y < best.Y {
				best = d
			}
		case config.SideBottom:
			if d.Y+d.H > best.Y+best.H {
				best = d
			}
		case config.SideLeft:
			if d.X < best.X {
				best = d
			}
		case config.SideRight:
			if d.X+d.W > best.X+best.W {
				best = d
			}
		}
	}
	return best
}

func ComputePeerRect(displays []Display, peerW, peerH float64, cfg config.ScreenLayout) Rect {
	target := SelectTargetDisplay(displays, cfg).Rect()
	if peerW <= 0 {
		peerW = 1920
	}
	if peerH <= 0 {
		peerH = 1080
	}
	slide := math.Max(-1.0, math.Min(1.0, cfg.Slide))

	switch cfg.Side {
	case config.SideBottom:
		minTouch := 0.12 * math.Min(target.W, peerW)
		minX := target.X - peerW + minTouch
		maxX := target.X + target.W - minTouch
		cx := target.X + (target.W-peerW)/2.0
		var x float64
		if slide >= 0 {
			x = cx + slide*(maxX-cx)
		} else {
			x = cx + slide*(cx-minX)
		}
		return Rect{X: x, Y: target.Y + target.H, W: peerW, H: peerH}

	case config.SideLeft:
		minTouch := 0.12 * math.Min(target.H, peerH)
		minY := target.Y - peerH + minTouch
		maxY := target.Y + target.H - minTouch
		cy := target.Y + (target.H-peerH)/2.0
		var y float64
		if slide >= 0 {
			y = cy + slide*(maxY-cy)
		} else {
			y = cy + slide*(cy-minY)
		}
		return Rect{X: target.X - peerW, Y: y, W: peerW, H: peerH}

	case config.SideRight:
		minTouch := 0.12 * math.Min(target.H, peerH)
		minY := target.Y - peerH + minTouch
		maxY := target.Y + target.H - minTouch
		cy := target.Y + (target.H-peerH)/2.0
		var y float64
		if slide >= 0 {
			y = cy + slide*(maxY-cy)
		} else {
			y = cy + slide*(cy-minY)
		}
		return Rect{X: target.X + target.W, Y: y, W: peerW, H: peerH}

	default: // SideTop
		minTouch := 0.12 * math.Min(target.W, peerW)
		minX := target.X - peerW + minTouch
		maxX := target.X + target.W - minTouch
		cx := target.X + (target.W-peerW)/2.0
		var x float64
		if slide >= 0 {
			x = cx + slide*(maxX-cx)
		} else {
			x = cx + slide*(cx-minX)
		}
		return Rect{X: x, Y: target.Y - peerH, W: peerW, H: peerH}
	}
}

func pointInsideAnyDisplay(displays []Display, x, y float64) bool {
	for _, d := range displays {
		if x >= d.X && x < d.X+d.W && y >= d.Y && y < d.Y+d.H {
			return true
		}
	}
	return false
}

// TryCrossHostToPeer checks whether Host cursor (hx, hy) moving by (dx, dy) leaves all Host displays
// directly across ANY touching seam into PeerRect (including L-corner pockets touching two displays!).
func TryCrossHostToPeer(displays []Display, peer Rect, hx, hy, dx, dy float64) (float64, float64, bool) {
	const eps = 3.0
	const probeStep = 4.0

	// 1) Crossing upward into Peer's bottom edge (peer.Y + peer.H)
	if dy < 0 && math.Abs(hy-(peer.Y+peer.H)) <= eps && hx >= peer.X && hx <= peer.X+peer.W {
		if !pointInsideAnyDisplay(displays, hx, peer.Y+peer.H-probeStep) {
			return clamp(hx-peer.X, 2, peer.W-3), math.Max(0, peer.H-10.0), true
		}
	}
	// 2) Crossing downward into Peer's top edge (peer.Y)
	if dy > 0 && math.Abs(hy-peer.Y) <= eps && hx >= peer.X && hx <= peer.X+peer.W {
		if !pointInsideAnyDisplay(displays, hx, peer.Y+probeStep) {
			return clamp(hx-peer.X, 2, peer.W-3), math.Min(peer.H-1, 10.0), true
		}
	}
	// 3) Crossing leftward into Peer's right edge (peer.X + peer.W)
	if dx < 0 && math.Abs(hx-(peer.X+peer.W)) <= eps && hy >= peer.Y && hy <= peer.Y+peer.H {
		if !pointInsideAnyDisplay(displays, peer.X+peer.W-probeStep, hy) {
			return math.Max(0, peer.W-10.0), clamp(hy-peer.Y, 2, peer.H-3), true
		}
	}
	// 4) Crossing rightward into Peer's left edge (peer.X)
	if dx > 0 && math.Abs(hx-peer.X) <= eps && hy >= peer.Y && hy <= peer.Y+peer.H {
		if !pointInsideAnyDisplay(displays, peer.X+probeStep, hy) {
			return math.Min(peer.W-1, 10.0), clamp(hy-peer.Y, 2, peer.H-3), true
		}
	}
	return 0, 0, false
}

// AdvanceOrCrossPeerToHost advances Peer cursor (px, py) by (dx, dy), returning (hostX, hostY, true)
// whenever the cursor crosses ANY touching edge of PeerRect back into ANY Host display!
func AdvanceOrCrossPeerToHost(displays []Display, peer Rect, px, py, dx, dy float64) (float64, float64, bool) {
	nx := px + dx
	ny := py + dy
	gx := peer.X + nx
	gy := peer.Y + ny

	const seamTol = 6.0
	const grace = 14.0

	// Moving down off Peer's bottom edge -> check any Host display whose top edge touches Peer's bottom
	if dy > 0 && ny >= peer.H-1 {
		for _, d := range displays {
			if math.Abs(d.Y-(peer.Y+peer.H)) <= seamTol {
				lo := math.Max(d.X, peer.X)
				hi := math.Min(d.X+d.W, peer.X+peer.W)
				if hi > lo && gx >= lo-grace && gx <= hi+grace {
					return clamp(gx, d.X+2, d.X+d.W-3), d.Y + 4, true
				}
			}
		}
	}
	// Moving up off Peer's top edge -> check any Host display whose bottom edge touches Peer's top
	if dy < 0 && ny <= 0 {
		for _, d := range displays {
			if math.Abs((d.Y+d.H)-peer.Y) <= seamTol {
				lo := math.Max(d.X, peer.X)
				hi := math.Min(d.X+d.W, peer.X+peer.W)
				if hi > lo && gx >= lo-grace && gx <= hi+grace {
					return clamp(gx, d.X+2, d.X+d.W-3), d.Y + d.H - 5, true
				}
			}
		}
	}
	// Moving right off Peer's right edge -> check any Host display whose left edge touches Peer's right
	if dx > 0 && nx >= peer.W-1 {
		for _, d := range displays {
			if math.Abs(d.X-(peer.X+peer.W)) <= seamTol {
				lo := math.Max(d.Y, peer.Y)
				hi := math.Min(d.Y+d.H, peer.Y+peer.H)
				if hi > lo && gy >= lo-grace && gy <= hi+grace {
					return d.X + 4, clamp(gy, d.Y+2, d.Y+d.H-3), true
				}
			}
		}
	}
	// Moving left off Peer's left edge -> check any Host display whose right edge touches Peer's left
	if dx < 0 && nx <= 0 {
		for _, d := range displays {
			if math.Abs((d.X+d.W)-peer.X) <= seamTol {
				lo := math.Max(d.Y, peer.Y)
				hi := math.Min(d.Y+d.H, peer.Y+peer.H)
				if hi > lo && gy >= lo-grace && gy <= hi+grace {
					return d.X + d.W - 5, clamp(gy, d.Y+2, d.Y+d.H-3), true
				}
			}
		}
	}

	return clamp(nx, 0, peer.W-1), clamp(ny, 0, peer.H-1), false
}

func clamp(v, lo, hi float64) float64 {
	if hi < lo {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
