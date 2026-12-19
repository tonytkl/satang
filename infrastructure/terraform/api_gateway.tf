resource "aws_apigatewayv2_api" "satang_api" {
  name          = "satang-api"
  protocol_type = "HTTP"
}

locals {
  # Transaction routes
  transaction_routes = {
    create_transaction = {
      method                  = "POST"
      path                    = "/api/v1.0/transactions"
      integration_uri         = module.lambdas["create_transaction"].invoke_arn
      lambda_function_name    = module.lambdas["create_transaction"].function_name
      permission_statement_id = "AllowExecutionFromAPIGatewayCreateTransaction"
    }
    get_transaction = {
      method                  = "GET"
      path                    = "/api/v1.0/transactions/{transaction_id}"
      integration_uri         = module.lambdas["get_transaction"].invoke_arn
      lambda_function_name    = module.lambdas["get_transaction"].function_name
      permission_statement_id = "AllowExecutionFromAPIGatewayGetTransaction"
    }
    list_transactions = {
      method                  = "GET"
      path                    = "/api/v1.0/transactions"
      integration_uri         = module.lambdas["list_transactions"].invoke_arn
      lambda_function_name    = module.lambdas["list_transactions"].function_name
      permission_statement_id = "AllowExecutionFromAPIGatewayListTransactions"
    }

    edit_transaction = {
      method                  = "PATCH"
      path                    = "/api/v1.0/transactions/{transaction_id}"
      integration_uri         = module.lambdas["edit_transaction"].invoke_arn
      lambda_function_name    = module.lambdas["edit_transaction"].function_name
      permission_statement_id = "AllowExecutionFromAPIGatewayEditTransaction"
    }
  }

  # Wallet routes
  wallet_routes = {
    create_wallet = {
      method                  = "POST"
      path                    = "/api/v1.0/wallets"
      integration_uri         = module.lambdas["create_wallet"].invoke_arn
      lambda_function_name    = module.lambdas["create_wallet"].function_name
      permission_statement_id = "AllowExecutionFromAPIGatewayCreateWallet"
    }
    get_wallet = {
      method                  = "GET"
      path                    = "/api/v1.0/wallets/{wallet_id}"
      integration_uri         = module.lambdas["get_wallet"].invoke_arn
      lambda_function_name    = module.lambdas["get_wallet"].function_name
      permission_statement_id = "AllowExecutionFromAPIGatewayGetWallet"
    }
    list_wallets = {
      method                  = "GET"
      path                    = "/api/v1.0/wallets"
      integration_uri         = module.lambdas["list_wallets"].invoke_arn
      lambda_function_name    = module.lambdas["list_wallets"].function_name
      permission_statement_id = "AllowExecutionFromAPIGatewayListWallets"
    }
    edit_wallet = {
      method                  = "PATCH"
      path                    = "/api/v1.0/wallets/{wallet_id}"
      integration_uri         = module.lambdas["edit_wallet"].invoke_arn
      lambda_function_name    = module.lambdas["edit_wallet"].function_name
      permission_statement_id = "AllowExecutionFromAPIGatewayEditWallet"
    }
  }

  category_routes = {
    create_category = {
      method                  = "POST"
      path                    = "/api/v1.0/categories"
      integration_uri         = module.lambdas["create_category"].invoke_arn
      lambda_function_name    = module.lambdas["create_category"].function_name
      permission_statement_id = "AllowExecutionFromAPIGatewayCreateCategory"
    }
    get_category = {
      method                  = "GET"
      path                    = "/api/v1.0/categories/{category_id}"
      integration_uri         = module.lambdas["get_category"].invoke_arn
      lambda_function_name    = module.lambdas["get_category"].function_name
      permission_statement_id = "AllowExecutionFromAPIGatewayGetCategory"
    }
    list_categories = {
      method                  = "GET"
      path                    = "/api/v1.0/categories"
      integration_uri         = module.lambdas["list_categories"].invoke_arn
      lambda_function_name    = module.lambdas["list_categories"].function_name
      permission_statement_id = "AllowExecutionFromAPIGatewayListCategories"
    }
    edit_category = {
      method                  = "PATCH"
      path                    = "/api/v1.0/categories/{category_id}"
      integration_uri         = module.lambdas["edit_category"].invoke_arn
      lambda_function_name    = module.lambdas["edit_category"].function_name
      permission_statement_id = "AllowExecutionFromAPIGatewayEditCategory"
    }
  }

  sync_routes = {
    sync = {
      method                  = "POST"
      path                    = "/api/v1.0/sync"
      integration_uri         = module.lambdas["sync"].invoke_arn
      lambda_function_name    = module.lambdas["sync"].function_name
      permission_statement_id = "AllowExecutionFromAPIGatewaySync"
    }
  }

  api_routes = merge(local.transaction_routes, local.wallet_routes, local.category_routes, local.sync_routes)
}

module "api_routes" {
  for_each = local.api_routes

  source = "./api_route/http_route"

  api_id                         = aws_apigatewayv2_api.satang_api.id
  api_execution_arn              = aws_apigatewayv2_api.satang_api.execution_arn
  integration_uri                = each.value.integration_uri
  integration_method             = "POST"
  route_key                      = "${each.value.method} ${each.value.path}"
  lambda_function_name           = each.value.lambda_function_name
  lambda_permission_statement_id = each.value.permission_statement_id
  authorizer_id                  = local.enable_cognito_auth ? aws_apigatewayv2_authorizer.cognito[0].id : ""
}

resource "aws_apigatewayv2_stage" "default" {
  api_id      = aws_apigatewayv2_api.satang_api.id
  name        = "$default"
  auto_deploy = true
}
