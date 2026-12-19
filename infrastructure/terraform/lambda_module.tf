locals {
  transaction_functions = {
    # Transactions
    create_transaction = {
      function_name = "satang-create-transaction"
      artifact_path = "../../aws/lambda/create_transaction.zip"
    }
    get_transaction = {
      function_name = "satang-get-transaction"
      artifact_path = "../../aws/lambda/get_transaction.zip"
    }
    list_transactions = {
      function_name = "satang-list-transactions"
      artifact_path = "../../aws/lambda/list_transactions.zip"
    }
    edit_transaction = {
      function_name = "satang-edit-transaction"
      artifact_path = "../../aws/lambda/edit_transaction.zip"
    }
  }
  wallet_functions = {
    # Wallets
    create_wallet = {
      function_name = "satang-create-wallet"
      artifact_path = "../../aws/lambda/create_wallet.zip"
    }
    get_wallet = {
      function_name = "satang-get-wallet"
      artifact_path = "../../aws/lambda/get_wallet.zip"
    }
    list_wallets = {
      function_name = "satang-list-wallets"
      artifact_path = "../../aws/lambda/list_wallets.zip"
    }
    edit_wallet = {
      function_name = "satang-edit-wallet"
      artifact_path = "../../aws/lambda/edit_wallet.zip"
    }
  }
  category_functions = {
    # Categories
    create_category = {
      function_name = "satang-create-category"
      artifact_path = "../../aws/lambda/create_category.zip"
    }
    get_category = {
      function_name = "satang-get-category"
      artifact_path = "../../aws/lambda/get_category.zip"
    }
    list_categories = {
      function_name = "satang-list-categories"
      artifact_path = "../../aws/lambda/list_categories.zip"
    }
    edit_category = {
      function_name = "satang-edit-category"
      artifact_path = "../../aws/lambda/edit_category.zip"
    }
  }
  sync_functions = {
    sync = {
      function_name = "satang-sync"
      artifact_path = "../../aws/lambda/sync.zip"
      timeout       = 15
    }
  }
  lambda_functions = merge(local.transaction_functions, local.wallet_functions, local.category_functions, local.sync_functions)
}

module "lambdas" {
  for_each = local.lambda_functions

  source          = "./lambda"
  lambda_role_arn = aws_iam_role.lambda_role.arn
  table_name      = aws_dynamodb_table.dynamodb_table.name
  environment     = var.environment
  function_name   = each.value.function_name
  artifact_path   = each.value.artifact_path
  timeout         = try(each.value.timeout, 3)

  depends_on = [
    aws_iam_role_policy_attachment.lambda_basic_execution,
    aws_iam_role_policy.lambda_dynamodb_access
  ]
}

