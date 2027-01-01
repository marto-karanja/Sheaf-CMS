<?php
/**
 * sheaf WordPress exporter. READ-ONLY: it runs SELECTs and WordPress getters
 * and prints one JSON bundle between marker lines. It writes nothing.
 *
 * Run on the WordPress host:
 *   wp eval-file exporter.php            (or: wp eval-file - < exporter.php)
 * Optional environment: SHEAF_EXPORT_SINCE=2026-12-01T00:00:00Z exports only
 * posts modified since then (terms, menus and settings are always complete).
 */
if (!defined('ABSPATH')) { fwrite(STDERR, "run with wp eval-file\n"); exit(1); }

global $wpdb, $shortcode_tags;
$p = $wpdb->prefix;
$since = getenv('SHEAF_EXPORT_SINCE') ?: '';

$out = [
  'format' => 'sheaf-wp-bundle',
  'version' => 1,
  'exported_at' => gmdate('c'),
  'since' => $since,
  'site' => [
    'home' => home_url('/'),
    'siteurl' => site_url('/'),
    'name' => get_bloginfo('name'),
    'description' => get_bloginfo('description'),
    'language' => get_bloginfo('language'),
    'permalink_structure' => get_option('permalink_structure'),
    'category_base' => get_option('category_base'),
    'tag_base' => get_option('tag_base'),
    'show_on_front' => get_option('show_on_front'),
    'page_on_front' => (int) get_option('page_on_front'),
    'page_for_posts' => (int) get_option('page_for_posts'),
    'posts_per_page' => (int) get_option('posts_per_page'),
    'timezone' => get_option('timezone_string'),
    'blog_public' => (int) get_option('blog_public'),
    'uploads_baseurl' => wp_get_upload_dir()['baseurl'],
    'theme' => get_stylesheet(),
    'active_plugins' => array_values((array) get_option('active_plugins')),
  ],
  'shortcodes' => array_keys((array) $shortcode_tags),
  'users' => [],
  'terms' => [],
  'posts' => [],
  'attachments' => [],
  'menus' => [],
  'redirections' => [],
  'comments' => [],
  'seo' => [],
  'shop' => null,
  'products' => [],
  'product_terms' => [],
];
$woo = function_exists('wc_get_product');

// Users: public names only (no email addresses or hashes).
foreach (get_users(['fields' => ['ID', 'user_login', 'user_nicename', 'display_name']]) as $u) {
  $out['users'][] = ['id' => (int) $u->ID, 'login' => $u->user_login, 'nicename' => $u->user_nicename, 'display_name' => $u->display_name];
}

// Terms for the taxonomies that have public archives.
foreach (['category', 'post_tag'] as $tax) {
  $terms = get_terms(['taxonomy' => $tax, 'hide_empty' => false]);
  if (is_wp_error($terms)) continue;
  foreach ($terms as $t) {
    $link = get_term_link($t);
    $out['terms'][] = [
      'id' => (int) $t->term_id, 'taxonomy' => $tax, 'slug' => $t->slug, 'name' => $t->name,
      'description' => $t->description, 'parent' => (int) $t->parent, 'count' => (int) $t->count,
      'link' => is_wp_error($link) ? '' : $link,
      'meta' => array_filter([
        'rank_math_title' => get_term_meta($t->term_id, 'rank_math_title', true),
        'rank_math_description' => get_term_meta($t->term_id, 'rank_math_description', true),
        'rank_math_robots' => get_term_meta($t->term_id, 'rank_math_robots', true),
      ]),
    ];
  }
}

// Posts and pages. Meta is limited to keys the importer understands.
$keep_meta = ['_thumbnail_id', '_wp_page_template', '_elementor_edit_mode', '_elementor_data',
  'rank_math_title', 'rank_math_description', 'rank_math_focus_keyword', 'rank_math_robots',
  'rank_math_canonical_url', 'rank_math_primary_category', 'rank_math_facebook_image',
  '_yoast_wpseo_title', '_yoast_wpseo_metadesc', '_yoast_wpseo_canonical', '_yoast_wpseo_meta-robots-noindex'];
$where = "post_type IN ('post','page'" . ($woo ? ",'product'" : "") . ") AND post_status IN ('publish','draft','pending','future','private')";
$args = [];
if ($since !== '') { $where .= " AND post_modified_gmt >= %s"; $args[] = gmdate('Y-m-d H:i:s', strtotime($since)); }
$sql = "SELECT ID FROM {$p}posts WHERE $where ORDER BY ID";
$ids = $wpdb->get_col($args ? $wpdb->prepare($sql, $args) : $sql);
foreach ($ids as $id) {
  $post = get_post($id);
  if (!$post) continue;
  $meta = [];
  foreach ($keep_meta as $k) {
    $v = get_post_meta($id, $k, true);
    if ($v === '' || $v === null || $v === false) continue;
    if ($k === '_elementor_data' && get_post_meta($id, '_elementor_edit_mode', true) !== 'builder') continue;
    $meta[$k] = $v;
  }
  $terms = [];
  foreach (['category', 'post_tag'] as $tax) {
    $ts = wp_get_post_terms($id, $tax, ['fields' => 'ids']);
    if (!is_wp_error($ts)) $terms[$tax] = array_map('intval', $ts);
  }
  $author = get_userdata($post->post_author);
  $out['posts'][] = [
    'id' => (int) $id, 'type' => $post->post_type, 'status' => $post->post_status, 'slug' => $post->post_name,
    'title' => $post->post_title, 'excerpt' => $post->post_excerpt, 'content' => $post->post_content,
    'date_gmt' => $post->post_date_gmt, 'modified_gmt' => $post->post_modified_gmt,
    'author' => $author ? $author->display_name : '', 'parent' => (int) $post->post_parent,
    'menu_order' => (int) $post->menu_order, 'comment_status' => $post->comment_status,
    'permalink' => $post->post_status === 'publish' ? get_permalink($post) : '',
    'terms' => $terms, 'meta' => $meta,
  ];
}

// WooCommerce products (read through WooCommerce's own getters). Orders and
// customers are never exported.
if ($woo) {
  $money = fn($v) => ($v === '' || $v === null) ? '' : (string) $v;
  $out['shop'] = [
    'currency' => get_woocommerce_currency(),
    'decimals' => (int) wc_get_price_decimals(),
    'prices_include_tax' => get_option('woocommerce_prices_include_tax') === 'yes',
    'pages' => [
      'shop' => (int) wc_get_page_id('shop'), 'cart' => (int) wc_get_page_id('cart'),
      'checkout' => (int) wc_get_page_id('checkout'), 'myaccount' => (int) wc_get_page_id('myaccount'),
    ],
  ];
  $names = fn($list) => is_wp_error($list) || !is_array($list) ? [] : array_values(array_map('strval', $list));
  foreach ($ids as $id) {
    if (get_post_type($id) !== 'product') continue;
    $pr = wc_get_product($id);
    if (!$pr) continue;
    $attrs = [];
    foreach ($pr->get_attributes() as $a) {
      if (!is_object($a) || !method_exists($a, 'is_taxonomy')) continue;
      $opts = $a->is_taxonomy() ? $names(wc_get_product_terms($id, $a->get_name(), ['fields' => 'names'])) : array_map('strval', $a->get_options());
      $attrs[] = ['name' => wc_attribute_label($a->get_name()), 'options' => $opts, 'variation' => (bool) $a->get_variation()];
    }
    $vars = [];
    if ($pr->is_type('variable')) {
      foreach ($pr->get_children() as $vid) {
        $v = wc_get_product($vid);
        if (!$v) continue;
        $va = [];
        foreach ($v->get_attributes() as $k => $val) {
          $label = $val;
          if ($val !== '' && taxonomy_exists($k)) { $term = get_term_by('slug', $val, $k); if ($term) $label = $term->name; }
          $va[] = ['name' => wc_attribute_label($k), 'value' => (string) $label];
        }
        $ms = $v->get_manage_stock();
        $vars[] = [
          'id' => (int) $vid, 'sku' => $v->get_sku(), 'status' => get_post_status($vid),
          'price' => $money($v->get_price()), 'regular_price' => $money($v->get_regular_price()), 'sale_price' => $money($v->get_sale_price()),
          'manage_stock' => $ms === 'parent' ? 'parent' : (bool) $ms, 'stock_quantity' => $v->get_stock_quantity(),
          'stock_status' => $v->get_stock_status(), 'backorders' => $v->get_backorders(), 'image_id' => (int) $v->get_image_id(),
          'attributes' => $va,
        ];
      }
    }
    $out['products'][] = [
      'id' => (int) $id, 'type' => $pr->get_type(), 'sku' => $pr->get_sku(),
      'price' => $money($pr->get_price()), 'regular_price' => $money($pr->get_regular_price()), 'sale_price' => $money($pr->get_sale_price()),
      'manage_stock' => (bool) $pr->get_manage_stock(), 'stock_quantity' => $pr->get_stock_quantity(),
      'stock_status' => $pr->get_stock_status(), 'backorders' => $pr->get_backorders(),
      'virtual' => (bool) $pr->get_virtual(), 'downloadable' => (bool) $pr->get_downloadable(),
      'product_url' => $pr->is_type('external') ? $pr->get_product_url() : '',
      'gallery_ids' => array_map('intval', $pr->get_gallery_image_ids()),
      'categories' => $names(wp_get_post_terms($id, 'product_cat', ['fields' => 'names'])),
      'tags' => $names(wp_get_post_terms($id, 'product_tag', ['fields' => 'names'])),
      'attributes' => $attrs, 'variations' => $vars,
    ];
  }
  $pcats = get_terms(['taxonomy' => 'product_cat', 'hide_empty' => false]);
  if (!is_wp_error($pcats)) {
    foreach ($pcats as $t) {
      $link = get_term_link($t);
      $out['product_terms'][] = ['id' => (int) $t->term_id, 'parent' => (int) $t->parent, 'slug' => $t->slug, 'name' => $t->name, 'link' => is_wp_error($link) ? '' : $link];
    }
  }
}

// Attachments (all of them: featured images may hang off any post).
foreach ($wpdb->get_col("SELECT ID FROM {$p}posts WHERE post_type = 'attachment' ORDER BY ID") as $id) {
  $m = wp_get_attachment_metadata($id);
  $out['attachments'][] = [
    'id' => (int) $id, 'url' => wp_get_attachment_url($id), 'file' => get_post_meta($id, '_wp_attached_file', true),
    'mime' => get_post_mime_type($id), 'width' => (int) ($m['width'] ?? 0), 'height' => (int) ($m['height'] ?? 0),
    'alt' => get_post_meta($id, '_wp_attachment_image_alt', true), 'caption' => wp_get_attachment_caption($id),
    'title' => get_the_title($id), 'parent' => (int) wp_get_post_parent_id($id),
    'sizes' => array_values(array_map(fn($s) => $s['file'], (array) ($m['sizes'] ?? []))),
  ];
}

// Menus with their theme locations.
$locations = get_nav_menu_locations();
foreach (wp_get_nav_menus() as $menu) {
  $items = [];
  foreach ((array) wp_get_nav_menu_items($menu->term_id) as $it) {
    $items[] = ['id' => (int) $it->ID, 'parent' => (int) $it->menu_item_parent, 'title' => $it->title, 'url' => $it->url,
      'object' => $it->object, 'object_id' => (int) $it->object_id, 'type' => $it->type, 'order' => (int) $it->menu_order];
  }
  $out['menus'][] = ['name' => $menu->name, 'slug' => $menu->slug,
    'locations' => array_keys(array_filter($locations, fn($v) => (int) $v === (int) $menu->term_id)), 'items' => $items];
}

// Rank Math redirections (table may not exist).
if ($wpdb->get_var($wpdb->prepare('SHOW TABLES LIKE %s', $p . 'rank_math_redirections'))) {
  foreach ($wpdb->get_results("SELECT sources, url_to, header_code, status FROM {$p}rank_math_redirections", ARRAY_A) as $r) {
    $out['redirections'][] = ['sources' => maybe_unserialize($r['sources']), 'url_to' => $r['url_to'],
      'code' => (int) $r['header_code'], 'status' => $r['status']];
  }
}

// Comments (approved and pending; no email or IP addresses).
foreach ($wpdb->get_results("SELECT comment_ID, comment_post_ID, comment_parent, comment_author, comment_author_url,
    comment_date_gmt, comment_content, comment_approved, comment_type FROM {$p}comments
    WHERE comment_approved IN ('0','1') AND comment_type IN ('', 'comment')", ARRAY_A) as $c) {
  $out['comments'][] = ['id' => (int) $c['comment_ID'], 'post' => (int) $c['comment_post_ID'], 'parent' => (int) $c['comment_parent'],
    'author' => $c['comment_author'], 'author_url' => $c['comment_author_url'], 'date_gmt' => $c['comment_date_gmt'],
    'content' => $c['comment_content'], 'approved' => $c['comment_approved'] === '1'];
}

// Site-level SEO settings.
$titles = (array) get_option('rank-math-options-titles');
$out['seo'] = array_filter([
  'plugin' => in_array('seo-by-rank-math/rank-math.php', (array) get_option('active_plugins'), true) ? 'rank-math' : (defined('WPSEO_VERSION') ? 'yoast' : ''),
  'separator' => $titles['title_separator'] ?? '',
  'homepage_title' => $titles['homepage_title'] ?? '',
  'homepage_description' => $titles['homepage_description'] ?? '',
  'knowledgegraph_name' => $titles['knowledgegraph_name'] ?? '',
]);

echo "\n@@SHEAF-BUNDLE-BEGIN@@\n";
echo wp_json_encode($out, JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_INVALID_UTF8_SUBSTITUTE);
echo "\n@@SHEAF-BUNDLE-END@@\n";
