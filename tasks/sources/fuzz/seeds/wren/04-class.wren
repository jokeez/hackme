class Vec {
  construct new(x, y) { _x = x; _y = y }
  x { _x }
  +(o) { Vec.new(_x + o.x, _y + o.y) }
}
System.print(Vec.new(1,2).x)
