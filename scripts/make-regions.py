# Builds catalog/regions/us-states.json: each state's area for its map pack.
# Natural Earth's state outlines stop at the coastline (and only roughly
# follow it), so coastal islands and shores near the edge fell outside the
# packs. Each state now gets its outline plus a 2 km margin, plus open water
# up to 25 km out: anything within reach that isn't another state's or
# country's land.
#
#   pip install shapely
#   python scripts/make-regions.py ne_50m_admin_1_states_provinces.geojson ne_50m_admin_0_countries.geojson catalog/regions/us-states.json
#
# The two inputs are Natural Earth GeoJSON files from
# https://github.com/nvkelso/natural-earth-vector/tree/master/geojson
# After changing the output, bump regionAreas in server/maps_catalog_test.go
# and run scripts/make-map-catalog.ps1.
import json, math, sys, warnings
warnings.filterwarnings('ignore', category=DeprecationWarning)
from shapely.geometry import shape, mapping, Polygon, MultiPolygon, box
from shapely.ops import unary_union, transform
from shapely import set_precision

OWN_KM, WATER_KM, SIMPLIFY_KM = 2.0, 25.0, 0.4

states = json.load(open(sys.argv[1]))
countries = json.load(open(sys.argv[2]))
us = [f for f in states['features'] if f['properties'].get('iso_a2') == 'US']
foreign = unary_union([shape(f['geometry']).buffer(0) for f in countries['features'] if f['properties']['ADM0_A3'] != 'USA'])
geoms = {f['properties']['postal']: shape(f['geometry']).buffer(0) for f in us}
names = {f['properties']['postal']: f['properties']['name'] for f in us}

def fold(g):
    # Alaska's Aleutians cross the antimeridian: move the eastern hemisphere
    # 360 degrees west so it's one shape.
    west = g.intersection(box(-180, -90, 0, 90))
    east = transform(lambda x, y, z=None: (x - 360, y), g.intersection(box(0, -90, 180, 90)))
    return unary_union([west, east])

def unfold(g):
    # Back into -180..180, splitting what lies west of -180.
    west = g.intersection(box(-540, -90, -180, 90))
    east = g.intersection(box(-180, -90, 180, 90))
    west = transform(lambda x, y, z=None: (x + 360, y), west)
    return unary_union([east, west])

out = []
for postal in sorted(geoms):
    g = geoms[postal]
    others = unary_union([foreign] + [v for k, v in geoms.items() if k != postal])
    if postal == 'AK':
        g, others = fold(g), fold(others)
    lat0 = g.centroid.y
    kx, ky = 111.32 * math.cos(math.radians(lat0)), 110.57
    to_km = lambda x, y, z=None: (x * kx, y * ky)
    to_deg = lambda x, y, z=None: (x / kx, y / ky)
    gk = transform(to_km, g)
    near = transform(to_km, others.intersection(transform(to_deg, gk.buffer(WATER_KM + 5).envelope)))
    region = unary_union([gk.buffer(OWN_KM), gk.buffer(WATER_KM).difference(near)])
    # Drop slivers and specks, fill holes, then simplify without losing coverage.
    parts = [Polygon(p.exterior) for p in (region.geoms if isinstance(region, MultiPolygon) else [region]) if p.area > 1.0]
    region = unary_union(parts).simplify(SIMPLIFY_KM).buffer(SIMPLIFY_KM, join_style=2)
    region = unary_union([Polygon(p.exterior) for p in (region.geoms if isinstance(region, MultiPolygon) else [region])])
    region = transform(to_deg, region)
    if postal == 'AK':
        region = unfold(region)
    region = set_precision(region, 0.0001)
    polys = region.geoms if isinstance(region, MultiPolygon) else [region]
    rings = []
    for p in polys:
        if p.is_empty:
            continue
        ring = [[round(x, 4), round(y, 4)] for x, y in p.exterior.coords[:-1]]
        rings.append([ring])
    w, s, e, n = region.bounds
    out.append({'postal': postal, 'name': names[postal], 'bbox': [round(w, 4), round(s, 4), round(e, 4), round(n, 4)], 'polygons': rings})
    print(postal, len(rings), sum(len(r[0]) for r in rings), file=sys.stderr)

json.dump({'source': 'Natural Earth 1:50m admin-1 states and admin-0 countries (public domain): each state plus a 2 km margin and open water up to 25 km offshore, simplified',
           'regions': out}, open(sys.argv[3], 'w'), separators=(',', ':'))
