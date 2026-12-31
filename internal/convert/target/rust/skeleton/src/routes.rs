use std::sync::Arc;

use axum::Router;

use crate::App;

/// Returns the handlers for all requests.
pub fn routes(app: Arc<App>) -> Router {
    Router::new().with_state(app)
}
