locals {
  enable_cognito_auth = lower(var.environment) != "local"
}

resource "aws_cognito_user_pool" "satang" {
  count = local.enable_cognito_auth ? 1 : 0

  name                     = "satang-${var.environment}"
  username_attributes      = ["email"]
  auto_verified_attributes = ["email"]

  password_policy {
    minimum_length                   = 12
    require_lowercase                = true
    require_numbers                  = true
    require_symbols                  = true
    require_uppercase                = true
    temporary_password_validity_days = 7
  }

  schema {
    attribute_data_type = "String"
    name                = "email"
    required            = true
    mutable             = true
  }

  schema {
    attribute_data_type = "String"
    name                = "name"
    required            = false
    mutable             = true
  }
}

resource "aws_cognito_user_pool_client" "satang" {
  count = local.enable_cognito_auth ? 1 : 0

  name                          = "satang-${var.environment}-client"
  user_pool_id                  = aws_cognito_user_pool.satang[0].id
  generate_secret               = false
  explicit_auth_flows           = ["ALLOW_USER_PASSWORD_AUTH", "ALLOW_USER_SRP_AUTH", "ALLOW_REFRESH_TOKEN_AUTH"]
  prevent_user_existence_errors = "ENABLED"
  access_token_validity         = 60
  id_token_validity             = 60
  refresh_token_validity        = 30
  token_validity_units {
    access_token  = "minutes"
    id_token      = "minutes"
    refresh_token = "days"
  }
}

resource "aws_apigatewayv2_authorizer" "cognito" {
  count = local.enable_cognito_auth ? 1 : 0

  api_id           = aws_apigatewayv2_api.satang_api.id
  name             = "satang-${var.environment}-cognito"
  authorizer_type  = "JWT"
  identity_sources = ["$request.header.Authorization"]

  jwt_configuration {
    audience = [aws_cognito_user_pool_client.satang[0].id]
    issuer   = "https://cognito-idp.${var.region}.amazonaws.com/${aws_cognito_user_pool.satang[0].id}"
  }
}
