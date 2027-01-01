package wpimport

// WooShop holds the WooCommerce settings the import needs.
type WooShop struct {
	Currency         string `json:"currency"`
	Decimals         int    `json:"decimals"`
	PricesIncludeTax bool   `json:"prices_include_tax"`
	Pages            struct {
		Shop      int64 `json:"shop"`
		Cart      int64 `json:"cart"`
		Checkout  int64 `json:"checkout"`
		MyAccount int64 `json:"myaccount"`
	} `json:"pages"`
}

// WooTerm is a product category.
type WooTerm struct {
	ID     int64  `json:"id"`
	Parent int64  `json:"parent"`
	Slug   string `json:"slug"`
	Name   string `json:"name"`
	Link   string `json:"link"`
}

// WooProduct is the commerce data of a product post (the post itself is in
// Bundle.Posts with type "product").
type WooProduct struct {
	ID            int64          `json:"id"`
	Type          string         `json:"type"` // simple, variable, external, grouped, ...
	SKU           string         `json:"sku"`
	Price         string         `json:"price"`
	RegularPrice  string         `json:"regular_price"`
	SalePrice     string         `json:"sale_price"`
	ManageStock   bool           `json:"manage_stock"`
	StockQuantity *float64       `json:"stock_quantity"`
	StockStatus   string         `json:"stock_status"` // instock, outofstock, onbackorder
	Backorders    string         `json:"backorders"`   // no, notify, yes
	Virtual       bool           `json:"virtual"`
	Downloadable  bool           `json:"downloadable"`
	ProductURL    string         `json:"product_url"`
	GalleryIDs    []int64        `json:"gallery_ids"`
	Categories    []string       `json:"categories"`
	Tags          []string       `json:"tags"`
	Attributes    []WooAttribute `json:"attributes"`
	Variations    []WooVariation `json:"variations"`
}

// WooAttribute is a product attribute such as Size.
type WooAttribute struct {
	Name      string   `json:"name"`
	Options   []string `json:"options"`
	Variation bool     `json:"variation"`
}

// WooVariation is one purchasable combination of a variable product.
type WooVariation struct {
	ID            int64         `json:"id"`
	SKU           string        `json:"sku"`
	Status        string        `json:"status"`
	Price         string        `json:"price"`
	RegularPrice  string        `json:"regular_price"`
	SalePrice     string        `json:"sale_price"`
	ManageStock   any           `json:"manage_stock"` // true, false or "parent"
	StockQuantity *float64      `json:"stock_quantity"`
	StockStatus   string        `json:"stock_status"`
	Backorders    string        `json:"backorders"`
	ImageID       int64         `json:"image_id"`
	Attributes    []WooVariantA `json:"attributes"`
}

// WooVariantA is one attribute value of a variation ("" means any).
type WooVariantA struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
